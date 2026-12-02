package middleware

import (
	"net/http/httptest"
	"strings"
	"testing"

	"orchids-api/internal/testutil"
)

func TestOutputEvidenceRecoversAfterOversizedFragmentedEvent(t *testing.T) {
	var detector tokenSSEDetector
	oversized := []byte("data: " + strings.Repeat("x", maxTokenEventBytes+1) + "\r\n\r\n")
	for i := 0; i < len(oversized); i += 127 {
		testutil.False(t, detector.observe(oversized[i:min(i+127, len(oversized))]), "oversized event counted as output")
	}
	testutil.False(t, cap(detector.line) > 64<<10 || cap(detector.data) > 64<<10, "oversized event retained in stream buffers")
	frame := []byte("event: content_block_delta\r\ndata: {\"delta\":{\"text\":\"你好\"}}\r\n\r\n")
	generated := false
	for _, part := range frame {
		generated = detector.observe([]byte{part}) || generated
	}
	if !generated || !detector.visible || detector.reasoning || detector.tool {
		t.Fatalf("normal event lost after overflow: %+v", detector)
	}
}

func TestOutputEvidenceSurvivesFragmentedWritesAndSeparatesReasoning(t *testing.T) {
	w := NewTracedResponseWriter(httptest.NewRecorder())
	w.Header().Set("Content-Type", "text/event-stream")
	w.Write([]byte("data: {\"choices\":[{\"delta\":{\"reasoning_content\":\"thought\"}}]}\n"))
	testutil.True(t, w.ContentWriteAt().IsZero(), "incomplete event counted")
	w.Write([]byte("\n"))
	testutil.False(t, w.ContentWriteAt().IsZero() || !w.visibleWriteAt.IsZero(), "reasoning confused with visible answer")
	w.Write([]byte("data: {\"choices\":[{\"delta\":{\"content\":\"answer\"}},{\"finish_reason\":\"length\"}]}\n\n"))
	if w.visibleWriteAt.IsZero() || !w.tokenDetector.reasoning || !isTokenTruncation(w.tokenDetector.finish) {
		t.Fatal("lost late text or finish evidence")
	}
}

func TestOutputSignalsControlFramesAndToolOnly(t *testing.T) {
	var d tokenSSEDetector
	if d.observe([]byte("data: {\"choices\":[{\"delta\":{\"role\":\"assistant\"}}]}\n\n: ping\n\n")) {
		t.Fatal("control counted as generation")
	}
	if !d.observe([]byte("data: {\"choices\":[{\"delta\":{\"tool_calls\":[{\"function\":{\"name\":\"run\"}}]}}]}\n\n")) || !d.tool || d.visible {
		t.Fatal("tool-only evidence lost")
	}
	d.observe([]byte("event: response.incomplete\ndata: {\"response\":{\"status\":\"incomplete\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n"))
	testutil.True(t, isTokenTruncation(d.finish), "Responses truncation lost")
}

func TestToolIdentityAloneDoesNotCountAsOutput(t *testing.T) {
	s := streamOutputSignals("", []byte(`{"choices":[{"delta":{"tool_calls":[{"id":"call_1"}]}}]}`))
	testutil.False(t, s.tool, "tool ID is not generated tool content")
}
