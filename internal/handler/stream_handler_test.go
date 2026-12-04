package handler

import (
	"bytes"
	"io"
	"strings"

	"net/http"

	"testing"

	"encoding/json"

	"orchids-api/internal/adapter"
	"orchids-api/internal/config"
	"orchids-api/internal/debug"
	"orchids-api/internal/httpserver"
	"orchids-api/internal/testutil"

	"orchids-api/internal/upstream"
)

type flushRecorder struct {
	header  http.Header
	buf     bytes.Buffer
	code    int
	flushes int
}

type failingResponseWriter struct {
	header http.Header
	err    error
}

func (w *failingResponseWriter) Header() http.Header {
	if w.header == nil {
		w.header = make(http.Header)
	}
	return w.header
}
func (w *failingResponseWriter) Write([]byte) (int, error) { return 0, w.err }
func (w *failingResponseWriter) WriteHeader(int)           {}
func (w *failingResponseWriter) Flush()                    {}

func newFlushRecorder() *flushRecorder { return &flushRecorder{header: make(http.Header), code: 200} }

func (r *flushRecorder) Header() http.Header         { return r.header }
func (r *flushRecorder) Write(b []byte) (int, error) { return r.buf.Write(b) }
func (r *flushRecorder) WriteHeader(statusCode int)  { r.code = statusCode }
func (r *flushRecorder) Flush()                      { r.flushes++ }

func TestMarshalSSEPayloads_ManualJSONEscapes(t *testing.T) {
	newline := string(byte('\n'))
	expectedText := "he" + "\"" + "llo" + newline + "next"
	raw := appendSSEContentBlockDeltaText(nil, 7, expectedText)
	var delta map[string]any
	testutil.NoError(t, json.Unmarshal(raw, &delta), "unmarshal text delta: %v")
	testutil.Equal(t, int(delta["index"].(float64)), 7)
	deltaObj := delta["delta"].(map[string]any)
	testutil.Equal(t, deltaObj["type"], "text_delta")
	testutil.EqualAny(t, deltaObj["text"], expectedText)

	expectedToolID := `tool_"1`
	expectedToolName := "Wr" + newline + "ite"
	raw = appendSSEContentBlockStartToolUse(nil, 3, expectedToolID, expectedToolName)
	var startPayload map[string]any
	testutil.NoError(t, json.Unmarshal(raw, &startPayload), "unmarshal tool start: %v")
	contentBlock := startPayload["content_block"].(map[string]any)
	testutil.EqualAny(t, contentBlock["id"], expectedToolID)
	testutil.EqualAny(t, contentBlock["name"], expectedToolName)

	expectedSignature := "sig\"" + newline + "next"
	rawBytes := appendSSEContentBlockStartThinking(nil, 4, expectedSignature)
	var thinkingStartPayload map[string]any
	testutil.NoError(t, json.Unmarshal(rawBytes, &thinkingStartPayload), "unmarshal thinking start: %v")
	thinkingBlock := thinkingStartPayload["content_block"].(map[string]any)
	testutil.Equal(t, thinkingBlock["type"], "thinking")
	testutil.EqualAny(t, thinkingBlock["signature"], expectedSignature)

	expectedPartialJSON := "{\"path\":\"a.txt\",\"content\":\"he\\\"llo" + newline + "next\"}"
	rawBytes = appendSSEContentBlockDeltaInputJSON(nil, 5, expectedPartialJSON)
	var inputJSONPayload map[string]any
	testutil.NoError(t, json.Unmarshal(rawBytes, &inputJSONPayload), "unmarshal input_json delta: %v")
	inputDelta := inputJSONPayload["delta"].(map[string]any)
	testutil.Equal(t, inputDelta["type"], "input_json_delta")
	testutil.EqualAny(t, inputDelta["partial_json"], expectedPartialJSON)

	expectedStopReason := "tool_\"use" + newline + "next"
	rawBytes = appendSSEMessageDelta(nil, expectedStopReason, 42)
	var msg map[string]any
	testutil.NoError(t, json.Unmarshal(rawBytes, &msg), "unmarshal message delta: %v")
	testutil.Equal(t, msg["type"], "message_delta")
	testutil.EqualAny(t, msg["delta"].(map[string]any)["stop_reason"], expectedStopReason)
	testutil.Equal(t, int(msg["usage"].(map[string]any)["output_tokens"].(float64)), 42)

	msgStartRaw := appendSSEMessageStart(nil, "msg_123", "claude-test", 12, 0)
	var msgStart map[string]any
	testutil.NoError(t, json.Unmarshal(msgStartRaw, &msgStart), "unmarshal message start: %v")
	testutil.Equal(t, msgStart["type"], "message_start")
	messageObj := msgStart["message"].(map[string]any)
	testutil.Equal(t, messageObj["id"], "msg_123")
	testutil.Equal(t, messageObj["model"], "claude-test")
	usageObj := messageObj["usage"].(map[string]any)
	testutil.Equal(t, int(usageObj["input_tokens"].(float64)), 12)
	testutil.Equal(t, int(usageObj["output_tokens"].(float64)), 0)

	plainText := "hello ??"
	rawBytes = appendSSEContentBlockDeltaText(nil, 9, plainText)
	var plainDelta map[string]any
	testutil.NoError(t, json.Unmarshal(rawBytes, &plainDelta), "unmarshal plain text delta: %v")
	testutil.EqualAny(t, plainDelta["delta"].(map[string]any)["text"], plainText)

	htmlEscaped := "<tag>&\u2028\u2029"
	rawBytes = appendSSEContentBlockDeltaText(nil, 10, htmlEscaped)
	testutil.Falsef(t, !bytes.Contains(rawBytes, []byte("\\u003c")) || !bytes.Contains(rawBytes, []byte("\\u003e")) || !bytes.Contains(rawBytes, []byte("\\u0026")), "expected html-sensitive bytes to be escaped, got: %s", rawBytes)
	testutil.Falsef(t, !bytes.Contains(rawBytes, []byte("\\u2028")) || !bytes.Contains(rawBytes, []byte("\\u2029")), "expected line separator bytes to be escaped, got: %s", rawBytes)
	var escapedDelta map[string]any
	testutil.NoError(t, json.Unmarshal(rawBytes, &escapedDelta), "unmarshal html escaped delta: %v")
	testutil.EqualAny(t, escapedDelta["delta"].(map[string]any)["text"], htmlEscaped)
}

func TestAppendSSEPayloadBuildersMatchMarshal(t *testing.T) {
	tests := []struct {
		name     string
		marshal  func() []byte
		appendTo func([]byte) []byte
	}{
		{
			name:     "tool start",
			marshal:  func() []byte { return appendSSEContentBlockStartToolUse(nil, 3, `tool_"1`, "Wr\nite") },
			appendTo: func(dst []byte) []byte { return appendSSEContentBlockStartToolUse(dst, 3, `tool_"1`, "Wr\nite") },
		},
		{
			name:     "text start",
			marshal:  func() []byte { return appendSSEContentBlockStartText(nil, 4) },
			appendTo: func(dst []byte) []byte { return appendSSEContentBlockStartText(dst, 4) },
		},
		{
			name:     "thinking start",
			marshal:  func() []byte { return appendSSEContentBlockStartThinking(nil, 5, "sig\n123") },
			appendTo: func(dst []byte) []byte { return appendSSEContentBlockStartThinking(dst, 5, "sig\n123") },
		},
		{
			name: "input json delta",
			marshal: func() []byte {
				return appendSSEContentBlockDeltaInputJSON(nil, 6, `{"path":"a.txt","content":"he\"llo"}`)
			},
			appendTo: func(dst []byte) []byte {
				return appendSSEContentBlockDeltaInputJSON(dst, 6, `{"path":"a.txt","content":"he\"llo"}`)
			},
		},
		{
			name:     "text delta",
			marshal:  func() []byte { return appendSSEContentBlockDeltaText(nil, 7, "hello\nworld") },
			appendTo: func(dst []byte) []byte { return appendSSEContentBlockDeltaText(dst, 7, "hello\nworld") },
		},
		{
			name:     "thinking delta",
			marshal:  func() []byte { return appendSSEContentBlockDeltaThinking(nil, 8, "step <1>") },
			appendTo: func(dst []byte) []byte { return appendSSEContentBlockDeltaThinking(dst, 8, "step <1>") },
		},
		{
			name:     "block stop",
			marshal:  func() []byte { return appendSSEContentBlockStop(nil, 9) },
			appendTo: func(dst []byte) []byte { return appendSSEContentBlockStop(dst, 9) },
		},
		{
			name:     "message delta",
			marshal:  func() []byte { return appendSSEMessageDelta(nil, "tool_use\nnext", 42) },
			appendTo: func(dst []byte) []byte { return appendSSEMessageDelta(dst, "tool_use\nnext", 42) },
		},
	}

	buf := make([]byte, 0, 256)
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			want := tt.marshal()
			got := tt.appendTo(buf[:0])
			testutil.Falsef(t, !bytes.Equal(got, want), "got=%s want=%s", got, want)
			buf = got[:0]
		})
	}
}

// newStreamTestHandler builds a stream handler over a flushing recorder for a
// test, and tears the logger and handler down with it.
func newStreamTestHandler(t *testing.T, streaming bool, format adapter.ResponseFormat) (*streamHandler, *flushRecorder) {
	t.Helper()
	rec := newFlushRecorder()
	logger := debug.New(false)
	sh := newStreamHandler(&config.Config{DebugEnabled: false}, rec, logger, streaming, format)
	t.Cleanup(func() { sh.release(); logger.Close() })
	return sh, rec
}

func TestStreamHandler_TextFlow_AnthropicSSE(t *testing.T) {
	sh, rec := newStreamTestHandler(t, true, adapter.FormatAnthropic)

	// seed a message_start so the stream resembles real output. For
	// "message_start" the live writer deliberately skips ensureMessageStartLocked,
	// so this writes exactly the one frame the retired writer wrote.
	sh.mu.Lock()
	sh.writeSSEBytesLocked("message_start", []byte(`{"type":"message_start"}`))
	sh.mu.Unlock()

	sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "text-start"}})
	sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "text-delta", "delta": "hi"}})
	sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "text-end"}})
	sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "finish", "finishReason": "stop"}})

	out := rec.buf.String()
	testutil.MustContain(t, out, "event: content_block_start")
	testutil.MustContain(t, out, "\"text\":\"hi\"")
	testutil.MustContain(t, out, "event: message_stop")
}

func TestStreamHandler_OpenAI_SendsDONEOnStop(t *testing.T) {
	sh, rec := newStreamTestHandler(t, true, adapter.FormatOpenAI)

	sh.finishResponse("end_turn")
	out := rec.buf.String()
	testutil.MustContain(t, out, "[DONE]")
}

func TestWriteSSEFrameBytes_Output(t *testing.T) {
	var buf bytes.Buffer
	testutil.NoError(t, httpserver.WriteSSEFrame(&buf, "content_block_delta", []byte("{\"type\":\"content_block_delta\"}")), "writeSSEFrameBytes: %v")
	got := buf.String()
	want := "event: content_block_delta\ndata: {\"type\":\"content_block_delta\"}\n\n"
	testutil.Equal(t, got, want)
}

func TestWriteOpenAIFrame_Output(t *testing.T) {
	var buf bytes.Buffer
	testutil.NoError(t, httpserver.WriteSSEFrame(&buf, "", []byte("{\"id\":\"msg_1\"}")), "writeOpenAIFrame: %v")
	got := buf.String()
	want := "data: {\"id\":\"msg_1\"}\n\n"
	testutil.Equal(t, got, want)
}

func TestExtractThinkingSignature(t *testing.T) {
	e := map[string]any{"signature": "sig"}
	testutil.Equal(t, extractThinkingSignature(e), "sig")
	e2 := map[string]any{"data": map[string]any{"signature": "sig2"}}
	testutil.Equal(t, extractThinkingSignature(e2), "sig2")
}

func TestStreamHandlerFlushesEverySparseReasoningDelta(t *testing.T) {
	for _, format := range []adapter.ResponseFormat{adapter.FormatAnthropic, adapter.FormatOpenAI} {
		sh, rec := newStreamTestHandler(t, true, format)
		sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "reasoning-start"}})
		for _, delta := range []string{"first", "second", "third"} {
			before := rec.flushes
			sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "reasoning-delta", "delta": delta}})
			if rec.flushes <= before || !strings.Contains(rec.buf.String(), delta) {
				t.Fatalf("format %v: sparse delta %q did not flush", format, delta)
			}
		}
	}
}

func TestStreamHandler_FirstReasoningDeltaFlushesWithoutNextEvent(t *testing.T) {
	for _, format := range []adapter.ResponseFormat{adapter.FormatAnthropic, adapter.FormatOpenAI} {
		sh, rec := newStreamTestHandler(t, true, format)
		sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "reasoning-start"}})
		before := rec.flushes
		sh.handleMessage(upstream.SSEMessage{Type: "model", Event: map[string]any{"type": "reasoning-delta", "delta": "first thought"}})
		if rec.flushes <= before || !strings.Contains(rec.buf.String(), "first thought") {
			t.Fatalf("format %v did not flush first reasoning delta: %s", format, rec.buf.String())
		}
	}
}

type shortFrameWriter struct{ flushRecorder }

func (w *shortFrameWriter) Write(p []byte) (int, error) { return len(p) - 1, nil }

func TestStreamHandler_FrameShortWriteCancelsUpstream(t *testing.T) {
	sh, _ := newStreamTestHandler(t, true, adapter.FormatAnthropic)
	w := &shortFrameWriter{}
	sh.w = w
	cancelled := false
	sh.cancelUpstream = func() { cancelled = true }
	sh.emitSSEFrameLocked("content_block_delta", []byte(`{"delta":"hello"}`), false)
	if !cancelled {
		t.Fatal("short write did not cancel upstream")
	}
	if err := sh.writeStreamFrameLocked("vendor_event", []byte(`{}`)); err != io.ErrShortWrite {
		t.Fatalf("short write = %v", err)
	}
}

func TestStreamHandler_FinishResponse_SuppressesGenericEmptyFallbackWhenRequested(t *testing.T) {
	sh, rec := newStreamTestHandler(t, true, adapter.FormatAnthropic)

	sh.finishResponse("end_turn")

	out := rec.buf.String()
	testutil.MustNotContain(t, out, "No output was presented to the user")
	testutil.MustContain(t, out, "event: message_stop")
}
