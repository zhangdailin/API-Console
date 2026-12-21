package grok

import (
	"bufio"
	"encoding/json"
	"errors"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"orchids-api/internal/chatwire"
	"orchids-api/internal/httpserver"
	"orchids-api/internal/middleware"
	"orchids-api/internal/responses"
	"orchids-api/internal/testutil"
)

func TestBuildChatDeliversContentBeforeUpstreamCompletion(t *testing.T) {
	body, upstream := io.Pipe()
	serve := middleware.CoalesceStreamFlush(func() time.Duration { return 2 * time.Millisecond })
	server := httptest.NewServer(serve(func(w http.ResponseWriter, r *http.Request) {
		defer body.Close()
		out := httpserver.NewSSEKeepalive(w, httpserver.SSEKeepaliveInterval, func() { _ = body.Close() })
		defer out.Close()
		(&Handler{}).streamBuildChat(out, &chatwire.Request{Model: "grok-4.7"}, body)
	}))
	defer server.Close()
	defer upstream.Close()
	client := server.Client()
	client.Timeout = 5 * time.Second
	go func() {
		_, _ = io.WriteString(upstream, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"first\"}\n\n")
	}()
	resp, err := client.Get(server.URL)
	testutil.NoError(t, err)
	defer resp.Body.Close()
	testutil.MustContain(t, resp.Header.Get("Cache-Control"), "no-transform")

	// Withhold the terminal event until the first text reaches a real HTTP reader.
	reader := bufio.NewReader(resp.Body)
	for {
		line, err := reader.ReadString('\n')
		testutil.NoError(t, err)
		if strings.Contains(line, `"content":"first"`) {
			break
		}
	}
	_, err = io.WriteString(upstream, "data: {\"type\":\"response.completed\",\"response\":{\"status\":\"completed\"}}\n\n")
	testutil.NoError(t, err)
	upstream.Close()
	tail, err := io.ReadAll(reader)
	testutil.NoError(t, err)
	testutil.MustContainAll(t, string(tail), `"finish_reason":"stop"`, "data: [DONE]")
}

func TestStreamBuildChatSeparatesReasoningFromContent(t *testing.T) {
	recorder := httptest.NewRecorder()
	stream := strings.Join([]string{
		"event: response.reasoning_summary_text.delta",
		`data: {"type":"response.reasoning_summary_text.delta","delta":"plan first"}`,
		"",
		"event: response.output_text.delta",
		`data: {"type":"response.output_text.delta","delta":"final answer"}`,
		"",
	}, "\n")
	(&Handler{}).streamBuildChat(recorder, &chatwire.Request{Model: "grok-4.3"}, strings.NewReader(stream))
	raw := recorder.Body.String()
	testutil.MustContain(t, raw, `"reasoning_content":"plan first"`)
	testutil.MustContain(t, raw, `"content":"final answer"`)
	testutil.MustNotContain(t, raw, `"content":"plan first"`)
}

func TestStreamBuildChatStreamsFirstReasoningSourceWithoutDuplicates(t *testing.T) {
	recorder := httptest.NewRecorder()
	stream := strings.Join([]string{
		"event: response.reasoning_summary_text.delta",
		`data: {"type":"response.reasoning_summary_text.delta","delta":"duplicate summary"}`,
		"",
		"event: response.reasoning_text.delta",
		`data: {"type":"response.reasoning_text.delta","delta":"raw reasoning"}`,
		"",
		"event: response.output_text.delta",
		`data: {"type":"response.output_text.delta","delta":"answer"}`,
		"",
	}, "\n")
	(&Handler{}).streamBuildChat(recorder, &chatwire.Request{Model: "grok-4.3"}, strings.NewReader(stream))
	raw := recorder.Body.String()
	testutil.Falsef(t, !strings.Contains(raw, `"reasoning_content":"duplicate summary"`) || strings.Contains(raw, "raw reasoning"), "first reasoning source should stream immediately without later duplication: %q", raw)
}

func TestCollectBuildChatSeparatesReasoningFromContent(t *testing.T) {
	recorder := httptest.NewRecorder()
	body := `{"id":"resp_1","output":[{"id":"rs_1","type":"reasoning","content":[{"type":"reasoning_text","text":"private plan"}],"summary":[{"type":"summary_text","text":"duplicate summary"}]},{"id":"msg_1","type":"message","content":[{"type":"output_text","text":"public answer"}]}]}`
	outcome := (&Handler{}).collectBuildChat(recorder, &chatwire.Request{Model: "grok-4.3"}, strings.NewReader(body))
	testutil.True(t, outcome.SawText, "a non-streaming answer with text must be journaled as visible output")
	var response map[string]any
	testutil.NoError(t, json.Unmarshal(recorder.Body.Bytes(), &response))
	choice := responses.InterfaceSlice(response["choices"])[0].(map[string]any)
	message := choice["message"].(map[string]any)
	testutil.Equal(t, message["content"], "public answer")
	testutil.Equal(t, message["reasoning_content"], "private plan")
}

type failingBuildStreamReader struct {
	served bool
}

func (r *failingBuildStreamReader) Read(dst []byte) (int, error) {
	if r.served {
		return 0, errors.New("upstream connection interrupted")
	}
	r.served = true
	return copy(dst, "data: {\"type\":\"response.output_text.delta\",\"delta\":\"hello\"}\n"), nil
}

func TestStreamBuildChatReportsMalformedSSEData(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&Handler{}).streamBuildChat(recorder, &chatwire.Request{Model: "grok-4.3"}, strings.NewReader("data: {not-json}\n"))

	body := recorder.Body.String()
	testutil.MustContainAll(t, body, "event: error", "Use the request ID", "data: [DONE]")
}

func TestStreamBuildChatReportsScannerError(t *testing.T) {
	recorder := httptest.NewRecorder()
	(&Handler{}).streamBuildChat(recorder, &chatwire.Request{Model: "grok-4.3"}, &failingBuildStreamReader{})

	body := recorder.Body.String()
	testutil.Falsef(t, !strings.Contains(body, "event: error") || !strings.Contains(body, "Use the request ID") || strings.Contains(body, "upstream connection interrupted") || !strings.Contains(body, "data: [DONE]"), "stream=%q want explicit SSE read error and terminator", body)
}
