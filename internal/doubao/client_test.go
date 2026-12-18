package doubao

import (
	"bytes"
	"compress/gzip"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"orchids-api/internal/config"
	"orchids-api/internal/debug"
	apperrors "orchids-api/internal/errors"
	"orchids-api/internal/httpclient"
	"orchids-api/internal/prompt"
	"orchids-api/internal/store"
	"orchids-api/internal/testutil"
	"orchids-api/internal/upstream"
)

func TestCookieJarRoundTripsAndFiltersPassportCSRF(t *testing.T) {
	jar := cookieJar{"sid": "one", "passport_csrf_token": "csrf"}
	testutil.Equal(t, jar.header(true), "sid=one")
	restored := decodeCookies(jar.encode())
	testutil.Equal(t, restored["sid"], "one")
	testutil.Equal(t, restored["passport_csrf_token"], "csrf")
}

func TestCookieHeaderFiltersEveryPassportCSRFPrefix(t *testing.T) {
	jar := cookieJar{"sid": "one", "passport_csrf_token": "a", "passport_csrf_token_default": "b"}
	testutil.Equal(t, jar.header(true), "sid=one")
}

// The IM gateway answers application/json with status 712012002 "unsupported
// encoding type"; only application/json; encoding=utf-8 reaches the handler.
func TestConversationCreateUsesIMEncodingContentTypeAndFingerprint(t *testing.T) {
	var gotType, gotFP string
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotType = r.Header.Get("Content-Type")
		gotFP = r.URL.Query().Get("fp")
		_, _ = io.WriteString(w, `{"status_code":0,"downlink_body":{"create_conv_downlink_body":{"conversation_info":{"conversation_id":"1234"}}}}`)
	}))
	defer server.Close()
	client := NewFromAccount(&store.Account{ClientCookie: `{"sid":"x"}`}, &config.Config{DoubaoBaseURL: server.URL})
	id, err := client.createConversation(context.Background(), cookieJar{"sid": "x", "s_v_web_id": "fp-1"}, "")
	testutil.NoError(t, err)
	testutil.Equal(t, id, "1234")
	testutil.Equal(t, gotType, "application/json; encoding=utf-8")
	testutil.Equal(t, gotFP, "fp-1")
}

func TestConversationCreateReportsUpstreamRefusal(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = io.WriteString(w, `{"status_code":712012002,"status_desc":"不支持编码类型"}`)
	}))
	defer server.Close()
	client := NewFromAccount(&store.Account{ClientCookie: `{"sid":"x"}`}, &config.Config{DoubaoBaseURL: server.URL})
	_, err := client.createConversation(context.Background(), client.jar(), "")
	testutil.Error(t, err)
	testutil.Falsef(t, !strings.Contains(err.Error(), "712012002") || !strings.Contains(err.Error(), "不支持编码类型"), "error=%v", err)
}

// encoding/json decodes JSON numbers into float64, and fmt.Sprint renders
// 710022004 as 7.10022004e+08. That silently turned a rate-limit refusal into an
// unclassified error, so the gateway retried a risk-control verdict 21 times.
func TestStreamErrorKeepsTheIntegerErrorCode(t *testing.T) {
	var payload map[string]any
	testutil.NoError(t, json.Unmarshal([]byte(`{"error_code":710022002,"error_msg":"busy"}`), &payload))
	err := upstreamStreamError(payload)
	testutil.Falsef(t, !strings.HasPrefix(err.Error(), "status=429:") || !strings.Contains(err.Error(), "710022002"), "error=%v", err)
}

// A shark_admin verify challenge cannot be answered by replaying the request,
// so it must not be classified as a plain rate limit that is retried.
func TestStreamErrorSurfacesTheHumanVerificationChallenge(t *testing.T) {
	decision := `{\"code\":\"10000\",\"from\":\"shark_admin\",\"type\":\"verify\",\"subtype\":\"semantic_reasoning\",\"detail\":\"token\"}`
	raw := `{"error_code":710022004,"error_msg":"rate limited","extra":{"ack":"1","decision":"` + decision + `"}}`
	var payload map[string]any
	testutil.NoError(t, json.Unmarshal([]byte(raw), &payload))
	err := upstreamStreamError(payload)
	if !strings.Contains(err.Error(), "requires human verification") || !strings.Contains(err.Error(), "shark_admin/verify/semantic_reasoning") {
		t.Fatalf("error=%v", err)
	}
	testutil.Falsef(t, strings.HasPrefix(err.Error(), "status=429"), "a verification challenge must not look retryable: %v", err)
}

// A downstream conversation id selects its own child conversation under the
// account root. Creating without a source id is idempotent and always returns
// the root, so isolation requires the child call.
func TestConversationIsIsolatedPerDownstreamID(t *testing.T) {
	created := 0
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		created++
		_, _ = io.WriteString(w, fmt.Sprintf(`{"status_code":0,"downlink_body":{"create_conv_downlink_body":{"conversation_info":{"conversation_id":"conv-%d"}}}}`, created))
	}))
	defer server.Close()
	prototype := NewFromAccount(&store.Account{ID: 9001, ClientCookie: `{"sid":"x"}`}, &config.Config{DoubaoBaseURL: server.URL})
	conversation := func(name string) string {
		client := prototype.scopedClient()
		testutil.NoError(t, client.bindConversationIdentity(t.Context(), name))
		id, err := client.conversationFor(t.Context(), client.jar())
		testutil.NoError(t, err)
		return id
	}
	alpha, alphaAgain, beta := conversation("alpha"), conversation("alpha"), conversation("beta")

	// root, alpha child, beta child.
	testutil.Equal(t, created, 3)
	testutil.Equal(t, alphaAgain, alpha)
	testutil.Falsef(t, alpha == beta, "two downstream conversations shared one upstream conversation: %q", alpha)
}

func TestConversationRequiresBoundIdentity(t *testing.T) {
	client := &Client{acc: &store.Account{ID: 9002}}
	if id, err := client.conversationFor(t.Context(), nil); id != "" || err == nil {
		t.Fatalf("unbound conversation: id=%q err=%v", id, err)
	}
}

func TestModelsCarryStableAliases(t *testing.T) {
	got := append([]Model(nil), models...)
	testutil.Equal(t, len(got), 5)
	for _, id := range []string{"doubao", "doubao-think", "doubao-expert", "doubao-work", "doubao-pro"} {
		model, ok := FindModel(strings.ToUpper(id))
		testutil.True(t, ok, "missing %s", id)
		testutil.False(t, model.ModelItemKey == "", "missing upstream mapping for %s", id)
	}
}

func TestConsumeStreamUsesDeltaAndFallsBackToSnapshot(t *testing.T) {
	deltas := []string{}
	text, err := consumeStream(strings.NewReader("event: CHUNK_DELTA\ndata: {\"text\":\"hello\"}\n\nevent: CHUNK_DELTA\ndata: {\"text\":\" world\"}\n\ndata: [DONE]\n\n"), func(value string) { deltas = append(deltas, value) })
	testutil.NoError(t, err)
	testutil.Equal(t, text, "hello world")
	testutil.Equal(t, strings.Join(deltas, ""), "hello world")
	fallback, err := consumeStream(strings.NewReader("event: STREAM_MSG_NOTIFY\ndata: {\"content\":{\"content_block\":[{\"content\":{\"text_block\":{\"text\":\"snapshot\"}}}]}}\n\n"), func(value string) { deltas = append(deltas, value) })
	testutil.NoError(t, err)
	testutil.Equal(t, fallback, "snapshot")
}

func TestConsumeStreamNeverFallsBackToUserEcho(t *testing.T) {
	text, err := consumeStream(strings.NewReader("event: FULL_MSG_NOTIFY\ndata: {\"message\":{\"message_id\":\"user\"}}\n\nevent: STREAM_MSG_NOTIFY\ndata: {\"message\":{\"message_id\":\"user\"},\"content\":{\"content_block\":[{\"content\":{\"text_block\":{\"text\":\"prompt\"}}}]}}\n\n"), func(string) {})
	testutil.Falsef(t, !errors.Is(err, errIncompleteChatStream), "expected missing answer error, got %v", err)
	testutil.Equal(t, text, "")
}

// An image answer carries no text at all: the only content is a creation block
// whose later snapshots repeat the same image. The turn must still produce
// output, once per image.
func TestConsumeStreamEmitsGeneratedImagesOnce(t *testing.T) {
	placeholder := `event: STREAM_CHUNK
data: {"message_id":"bot","patch_op":[{"patch_object":1,"patch_value":{"content_block":[{"block_type":2074,"content":{"creation_block":{"creations":[{"id":"c1","image":{"status":1,"placeholder":{"width":2048,"height":2048}}}]}}}]}}]}

`
	final := `event: STREAM_CHUNK
data: {"message_id":"bot","patch_op":[{"patch_object":1,"patch_value":{"content_block":[{"block_type":2074,"content":{"creation_block":{"creations":[{"id":"c1","image":{"image_thumb":{"url":"https://cdn.example/thumb.png"},"image_ori_raw":{"url":"https://cdn.example/original.png"}}}]}}}]}}]}

`
	repeat := `event: STREAM_MSG_NOTIFY
data: {"message":{"message_id":"bot"},"content":{"content_block":[{"block_type":2074,"content":{"creation_block":{"creations":[{"id":"c1","image":{"image_ori":{"url":"https://cdn.example/original.png"}}}]}}}]}}

`
	var emitted []string
	text, err := consumeStream(strings.NewReader(placeholder+final+repeat), func(value string) { emitted = append(emitted, value) })
	testutil.NoError(t, err)
	testutil.Falsef(t, strings.Count(text, "https://cdn.example/original.png") != 1, "text=%q", text)
	testutil.Falsef(t, strings.Contains(text, "thumb.png"), "the original should win over the thumbnail: %q", text)
	if !strings.Contains(strings.Join(emitted, ""), "![generated image 1](https://cdn.example/original.png)") {
		t.Fatalf("emitted=%q", emitted)
	}
}

// A chat answer can open with patch_type 1 fragments and continue with
// CHUNK_DELTA events. Both are incremental, so dropping either truncates the
// answer (observed: "PROBE-9f2c71" arrived as PRO, BE, then -9f2c71).
func TestConsumeStreamJoinsPatchFragmentsAndDeltas(t *testing.T) {
	stream := `event: STREAM_CHUNK
data: {"message_id":"bot","patch_op":[{"patch_object":1,"patch_value":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":"PRO"}},"patch_type":1}]}}]}

event: STREAM_CHUNK
data: {"message_id":"bot","patch_op":[{"patch_object":1,"patch_value":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":"BE"}},"patch_type":1}]}}]}

event: CHUNK_DELTA
data: {"text":"-9f2c71"}

data: [DONE]

`
	var emitted []string
	text, err := consumeStream(strings.NewReader(stream), func(v string) { emitted = append(emitted, v) })
	testutil.NoError(t, err)
	testutil.Equal(t, text, "PROBE-9f2c71")
	testutil.Equal(t, strings.Join(emitted, ""), "PROBE-9f2c71")
}

// A non-1 patch type carries the whole answer so far and must not be appended.
func TestConsumeStreamTreatsOtherPatchTypesAsSnapshots(t *testing.T) {
	stream := `event: STREAM_MSG_NOTIFY
data: {"content":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":"hello"}},"patch_type":2}]}}

event: STREAM_MSG_NOTIFY
data: {"content":{"content_block":[{"block_type":10000,"content":{"text_block":{"text":"hello world"}},"patch_type":2}]}}

`
	text, err := consumeStream(strings.NewReader(stream), func(string) {})
	testutil.NoError(t, err)
	testutil.Equal(t, text, "hello world")
}

func TestToolEnvelopeOnlyEmitsDeclaredObjectArguments(t *testing.T) {
	var messages []upstream.SSEMessage
	emitToolOrText(`{"tool_calls":[{"name":"read","arguments":{"path":"a"}},{"name":"other","arguments":{}}]}`, []any{map[string]any{"type": "function", "function": map[string]any{"name": "read"}}}, func(message upstream.SSEMessage) { messages = append(messages, message) })
	testutil.Equal(t, len(messages), 1)
	testutil.Equal(t, messages[0].Type, "model.tool-call")
	testutil.Equal(t, messages[0].Event["toolName"], "read")
}

func TestAccountInfoAndQRRequestUseConfiguredHosts(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/passport/account/info/v2/":
			_, _ = io.WriteString(w, `{"data":{"user_id_str":"42","name":"Doubao"}}`)
		case "/passport/web/get_qrcode/":
			_, _ = io.WriteString(w, `{"data":{"error_code":0,"token":"token","qrcode_index_url":"https://www.doubao.com/flow-account/scan-login?x=1","expire_time_in":120}}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer server.Close()
	client := NewFromAccount(&store.Account{ClientCookie: `{"sid":"x"}`, DoubaoDeviceID: "1000000000000000001", DoubaoWebID: "1000000000000000002", DoubaoTeaUUID: "1000000000000000002"}, &config.Config{DoubaoBaseURL: server.URL, DoubaoAccountsURL: server.URL})
	info, err := client.AccountInfo(context.Background(), client.jar())
	testutil.NoError(t, err)
	testutil.Equal(t, info.UserID, "42")
	qr, err := fetchQR(context.Background(), client, client.jar())
	testutil.NoError(t, err)
	testutil.Equal(t, qr.token, "token")
	if !strings.Contains(qr.target, "scan-login") {
		t.Fatalf("target=%q", qr.target)
	}
}

func TestPassportHeadersAndQRFailuresKeepUsefulSafeDetail(t *testing.T) {
	client := NewFromAccount(nil, &config.Config{})
	headers := client.headers(cookieJar{"passport_csrf_token": "csrf"}, true)
	testutil.Equal(t, headers.Get("Sec-Fetch-Site"), "same-site")
	testutil.Equal(t, headers.Get("X-Tt-Passport-Csrf-Token"), "csrf")
	payload, detail := decodeQRResponse([]byte(`{"data":{"error_code":2035,"description":"invalid request"}}`))
	testutil.Equal(t, payload.ErrorCode, 2035)
	testutil.Falsef(t, !strings.Contains(detail, "2035") || !strings.Contains(detail, "invalid request"), "detail=%q", detail)
}

func TestFetchQRReportsBothUpstreamFailures(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusForbidden)
		_, _ = io.WriteString(w, `{"data":{"error_code":2035,"description":"invalid request"}}`)
	}))
	defer server.Close()
	client := NewFromAccount(nil, &config.Config{DoubaoBaseURL: server.URL, DoubaoAccountsURL: server.URL})
	_, err := fetchQR(context.Background(), client, cookieJar{})
	testutil.Error(t, err)
	testutil.Falsef(t, !strings.Contains(err.Error(), "http=403") || !strings.Contains(err.Error(), "2035"), "error=%v", err)
}

func TestFetchQRDecodesCompressedPassportJSON(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Encoding", "gzip")
		writer := gzip.NewWriter(w)
		_, _ = writer.Write([]byte(`{"data":{"error_code":0,"token":"token","qrcode_index_url":"https://www.doubao.com/flow-account/scan-login?x=1","expire_time_in":120}}`))
		_ = writer.Close()
	}))
	defer server.Close()
	client := NewFromAccount(nil, &config.Config{DoubaoBaseURL: server.URL, DoubaoAccountsURL: server.URL})
	qr, err := fetchQR(context.Background(), client, cookieJar{})
	testutil.NoError(t, err)
	testutil.Equal(t, qr.token, "token")
}

func TestChatBodyUsesConfiguredModel(t *testing.T) {
	pro, _ := FindModel("doubao-pro")
	raw, err := chatBodyWithAttachments("conversation", "local_test", "hello", pro, nil)
	testutil.NoError(t, err)
	if !bytes.Contains(raw, []byte(`"model_item_key":"5"`)) || !bytes.Contains(raw, []byte(`"mode_id":"3"`)) {
		t.Fatalf("body missing pro route: %s", raw)
	}
	thinking, _ := FindModel("doubao-think")
	think, err := chatBodyWithAttachments("conversation", "local_test", "hello", thinking, nil)
	testutil.NoError(t, err)
	testutil.True(t, bytes.Contains(think, []byte(`"need_deep_think":1`)) && bytes.Contains(think, []byte(`"use_deep_think":"1"`)),
		"thinking alias lacked the upstream selector")
}

// The builder split must keep every field the web client depends on, including
// the duplicated values that live in both option and ext.
func TestChatBodyKeepsTheWebClientEnvelope(t *testing.T) {
	model, _ := FindModel("doubao-work")
	raw, err := chatBodyWithAttachments("conv-1", "local_test", "hello", model, nil)
	testutil.NoError(t, err)
	var body map[string]any
	testutil.NoError(t, json.Unmarshal(raw, &body))
	meta, _ := body["client_meta"].(map[string]any)
	testutil.Falsef(t, meta["conversation_id"] != "conv-1" || meta["bot_id"] != botID, "client_meta=%v", meta)
	option, _ := body["option"].(map[string]any)
	for _, key := range []string{"conversation_init_option", "conversation_init_ext", "model_config", "aggregate_params"} {
		testutil.Falsef(t, option[key] == nil, "option missing %s: %v", key, option)
	}
	if option["agent_mode"] != float64(1) || option["conversation_mode"] != float64(2) {
		t.Fatalf("work route lost its agent/conversation mode: %v", option)
	}
	ext, _ := body["ext"].(map[string]any)
	testutil.Falsef(t, ext["agent_mode"] != "1" || ext["general_task_param"] != `{"server_do_compare":true}`, "ext=%v", ext)
	msgs, _ := body["messages"].([]any)
	if len(msgs) != 1 {
		t.Fatalf("messages=%v", body["messages"])
	}
}

// The page sends a fixed option envelope. Dropping the no-op fields made an
// attachment turn look hand-built: the model reported no image until every
// field the reference project documented was present.
func TestChatBodyKeepsTheFullOptionEnvelope(t *testing.T) {
	model, _ := FindModel("doubao")
	raw, err := chatBodyWithAttachments("conv-1", "local_test", "hello", model, nil)
	testutil.NoError(t, err)
	var body struct {
		Option map[string]json.RawMessage `json:"option"`
	}
	testutil.NoError(t, json.Unmarshal(raw, &body))
	for _, key := range []string{
		"send_message_scene", "collect_id", "is_audio", "answer_with_suggest", "tts_switch",
		"need_deep_think", "click_clear_context", "from_suggest", "is_regen", "is_replace",
		"is_from_click_option", "is_from_click_softlink", "disable_sse_cache",
		"select_text_action", "is_select_text", "resend_for_regen", "scene_type",
		"unique_key", "start_seq", "regen_query_id", "edit_query_id", "regen_instruction",
		"no_replace_for_regen", "message_from", "shared_app_name", "shared_app_id",
		"is_ai_playground", "is_old_user", "recovery_option", "message_storage_type",
		"related_deleted_message_ids", "connector_info_list",
	} {
		if _, ok := body.Option[key]; !ok {
			t.Errorf("option is missing %s", key)
		}
	}
}

// A chat-only channel must not advertise Messages or Responses: clients use the
// capability list to choose a wire format, and those routes are unregistered.
func TestPublishedModelsAdvertiseChatOnly(t *testing.T) {
	rows := publishedModels([]*store.Account{{
		AccountType: "doubao", ClientCookie: `{"sid":"x"}`, DoubaoVerifiedAt: time.Now(),
	}}, time.Now())
	if len(rows) != len(models) {
		t.Fatalf("rows=%d", len(rows))
	}
	for _, row := range rows {
		// Chat is the only wire protocol; images are a chat content capability.
		// /messages and /responses are not routed, so they must not be claimed.
		if !slices.Contains(row.Capabilities, store.CapabilityChat) {
			t.Fatalf("%s does not advertise chat: %v", row.ModelID, row.Capabilities)
		}
		for _, forbidden := range []string{store.CapabilityMessages, store.CapabilityResponses} {
			if slices.Contains(row.Capabilities, forbidden) {
				t.Fatalf("%s must not advertise %s: %v", row.ModelID, forbidden, row.Capabilities)
			}
		}
	}
	stale := publishedModels([]*store.Account{{
		AccountType: "doubao", ClientCookie: `{"sid":"x"}`, DoubaoVerifiedAt: time.Now().Add(-48 * time.Hour),
	}}, time.Now())
	if len(stale) != 0 {
		t.Fatalf("a stale observation published %d routes", len(stale))
	}
}

// The upload signature has to stay byte-for-byte stable: the gateway rejects a
// mismatch with InvalidAuthorization, and the only way to notice is a live call.
func TestSigV4AuthorizationShape(t *testing.T) {
	creds := uploadCredentials{
		AccessKey:    "AKTEST",
		SecretKey:    "secret",
		SessionToken: "token",
	}
	got := sigV4Authorization(creds, "20261111T010203Z", http.MethodGet, "/", "Action=ApplyImageUpload&Version=2018-08-01")
	for _, want := range []string{
		"AWS4-HMAC-SHA256 Credential=AKTEST/20261111/cn-north-1/imagex/aws4_request",
		"SignedHeaders=x-amz-date;x-amz-security-token",
		"Signature=",
	} {
		testutil.Falsef(t, !strings.Contains(got, want), "authorization missing %q: %s", want, got)
	}
	if got != sigV4Authorization(creds, "20261111T010203Z", http.MethodGet, "/", "Action=ApplyImageUpload&Version=2018-08-01") {
		t.Fatal("signature is not deterministic")
	}
}

// Signed query pairs must be encoded and sorted, or the signature differs from
// the one the object store recomputes.
func TestCanonicalQueryEncodesAndSorts(t *testing.T) {
	testutil.Equal(t, canonicalQuery("b=2&a=1&a=0"), "a=0&a=1&b=2")
	testutil.Equal(t, canonicalQuery("FileExtension=.txt"), "FileExtension=.txt")
}

// Attachment blocks must precede the text block and reference the uploaded uri.
func TestAttachmentMessagesCarryTheUploadedURI(t *testing.T) {
	messages := attachmentMessages([]storeURI{{URI: "tos-cn-i-x/a.txt", Name: "a.txt", Size: 3}})
	testutil.Falsef(t, len(messages) != 1, "messages=%v", messages)
	raw, _ := json.Marshal(messages[0])
	for _, want := range []string{`"block_type":10052`, `"uri":"tos-cn-i-x/a.txt"`, `"name":"a.txt"`, `"upload_status":1`} {
		testutil.Falsef(t, !strings.Contains(string(raw), want), "attachment missing %s: %s", want, raw)
	}
}

// Images and files use different attachment shapes; the model ignores an image
// sent with the file shape.
func TestImageAttachmentUsesTheImageShape(t *testing.T) {
	messages := attachmentMessages([]storeURI{{URI: "tos-cn-i-x/a.png", Name: "a.png", Size: 9, Image: true}})
	raw, _ := json.Marshal(messages[0])
	for _, want := range []string{`"type":1`, `"uri":"tos-cn-i-x/a.png"`, `"image_ori":{`, `"parse_state":0`} {
		testutil.Falsef(t, !strings.Contains(string(raw), want), "image attachment missing %s: %s", want, raw)
	}
	testutil.Falsef(t, strings.Contains(string(raw), `"file":`), "an image must not use the file shape: %s", raw)
}

func TestAttachmentDataDecodesInlineFiles(t *testing.T) {
	data, name, ok := attachmentData(prompt.ContentBlock{
		Type:     "input_file",
		FileName: "probe.txt",
		FileData: "data:text/plain;base64," + base64.StdEncoding.EncodeToString([]byte("hello")),
	})
	testutil.True(t, ok)
	testutil.Equal(t, name, "probe.txt")
	testutil.Equal(t, string(data), "hello")

	_, _, remote := attachmentData(prompt.ContentBlock{Type: "input_file", URL: "https://example.com/a.txt"})
	testutil.False(t, remote, "a remote URL must not trigger a server-side fetch")
}

// URLs in the prompt are expanded, deduplicated, and capped so one turn cannot
// turn into an unbounded fan-out of outbound requests.
func TestPromptURLsAreExtractedInOrderAndCapped(t *testing.T) {
	got := promptURLs("see https://a.example/one.txt and https://b.example/two, again https://a.example/one.txt plus https://c.example/three and https://d.example/four", 3)
	testutil.Falsef(t, len(got) != 3, "got %v", got)
	testutil.Equal(t, got[0], "https://a.example/one.txt")
	testutil.Equal(t, got[1], "https://b.example/two")
	testutil.Equal(t, got[2], "https://c.example/three")
}

func TestPromptURLsIgnoreNonHTTPSchemes(t *testing.T) {
	got := promptURLs("file:///etc/passwd ftp://x/y data:text/plain,hi https://ok.example/a", 3)
	testutil.Falsef(t, len(got) != 1 || got[0] != "https://ok.example/a", "got %v", got)
}

func TestChatPromptExpandsOnlyCurrentUserLinksWithinBudget(t *testing.T) {
	const old = "https://old.example/page"
	const current = "https://new.example/a https://new.example/b https://new.example/c"
	req := upstream.UpstreamRequest{}
	testutil.NoError(t, json.Unmarshal([]byte(`[{"role":"user","content":"https://previous.example/"},{"role":"assistant","content":"`+old+`"},{"role":"user","content":[{"type":"text","text":"`+current+`"}]}]`), &req.Messages))
	var fetched []string
	fetch := func(_ context.Context, link string) (string, bool, error) {
		fetched = append(fetched, link)
		return strings.Repeat("豆", urlTextMaxBytes/3), true, nil
	}
	out, err := chatPrompt(t.Context(), req, false, fetch)
	testutil.NoError(t, err)
	testutil.Equal(t, strings.Join(fetched, " "), current)
	testutil.MustContainAll(t, out, old, "[Page content truncated.]")
	testutil.CheckNotContain(t, out, "[content of "+old+"]")
	baseLen := len(renderPrompt(req))
	if n := len(out) - baseLen; n > maxExpandedURLBytes || n < maxExpandedURLBytes-3 || !utf8.ValidString(out) {
		t.Fatalf("added %d bytes; want a UTF-8 expansion within the %d-byte budget", n, maxExpandedURLBytes)
	}

	fetched = nil
	req.Messages = req.Messages[:2]
	out, err = chatPrompt(t.Context(), req, false, fetch)
	testutil.NoError(t, err)
	testutil.Equal(t, len(fetched), 0)
	testutil.Equal(t, out, renderPrompt(req))
}

func TestChatPromptCountsToolInstructionsBeforeFetching(t *testing.T) {
	req := upstream.UpstreamRequest{Tools: []any{map[string]string{"description": strings.Repeat("x", maxChatPromptBytes)}}}
	testutil.NoError(t, json.Unmarshal([]byte(`[{"role":"user","content":"https://new.example/now"}]`), &req.Messages))
	_, err := chatPrompt(t.Context(), req, true, func(context.Context, string) (string, bool, error) {
		t.Fatal("a rejected prompt must not fetch its links")
		return "", false, nil
	})
	message, local := apperrors.LocalRequestMessage(err)
	testutil.True(t, local)
	testutil.MustContain(t, message, "128 KiB")
}

// The shared outbound guard must reject the addresses that turn this into an
// SSRF primitive. These are the classic targets.
func TestURLReadingRejectsInternalAddresses(t *testing.T) {
	blocked := []string{
		"http://127.0.0.1/admin",
		"http://localhost:3002/api/keys",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/internal",
		"http://192.168.1.1/",
		"http://[::1]/",
	}
	for _, raw := range blocked {
		if _, err := httpclient.CheckRemoteFetchTarget(context.Background(), raw, false); err == nil {
			t.Errorf("%s must be rejected", raw)
		}
	}
}

// The diagnostic for an unreadable answer names event and block layouts only;
// the text of a frame must never reach the log.
func TestShapeSummaryCarriesNoContent(t *testing.T) {
	var frame map[string]any
	testutil.NoError(t, json.Unmarshal([]byte(`{"message":{"content_block":[{"block_type":10040,"patch_type":2,"content":{"task_block":{"title":"secret plan"},"pc_event_block":""}}]}}`), &frame))
	shapes := map[string]int{"STREAM_MSG_NOTIFY": 1}
	blockShapes(frame, "STREAM_MSG_NOTIFY", shapes)
	summary := shapeSummary(shapes)
	testutil.MustContain(t, summary, "STREAM_MSG_NOTIFY/block_type=10040/patch_type=2/task_block x1")
	testutil.False(t, strings.Contains(summary, "secret"), "summary leaked frame content: "+summary)
}

// tool_choice has no upstream field, so a forced call is stated in the prompt.
func TestToolInstructionStatesAForcedChoice(t *testing.T) {
	tools := []any{map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}}}
	testutil.False(t, strings.Contains(toolInstruction(tools, "auto"), "You must call"), "auto must not force a call")
	testutil.MustContain(t, toolInstruction(tools, "required"), "You must call one of the declared functions")
	named := map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}}
	testutil.MustContain(t, toolInstruction(tools, named), `You must call the function "get_weather"`)
}

// Prose that merely contains braces is an answer, not a malformed envelope.
func TestEmitToolOrTextKeepsProseWithBraces(t *testing.T) {
	tools := []any{map[string]any{"type": "function", "function": map[string]any{"name": "get_weather"}}}
	var got []upstream.SSEMessage
	called := emitToolOrText("use {city} as the key", tools, func(m upstream.SSEMessage) { got = append(got, m) })
	testutil.False(t, called, "prose was reported as a tool call")
	testutil.Equal(t, len(got), 1)
	testutil.Equal(t, got[0].Event["delta"], any("use {city} as the key"))
}

// A verify challenge is recognised in both shapes the upstream sends its
// decision in, and worded so the account policy parks the account.
func TestStreamErrorRecognisesAVerifyChallenge(t *testing.T) {
	decision := `{\"from\":\"shark_admin\",\"type\":\"verify\",\"subtype\":\"semantic_reasoning\",\"detail\":\"d\"}`
	var asString, asObject map[string]any
	testutil.NoError(t, json.Unmarshal([]byte(`{"error_code":710022004,"extra":{"decision":"`+decision+`"}}`), &asString))
	testutil.NoError(t, json.Unmarshal([]byte(`{"error_code":710022004,"extra":{"decision":{"from":"shark_admin","type":"verify","detail":"d"}}}`), &asObject))
	parsed, rawObject := sharkDecision(asObject)
	testutil.True(t, parsed.needsVerification(), "an object decision was not read")
	testutil.MustContain(t, rawObject, `"shark_admin"`)

	err := upstreamStreamError(asString)
	testutil.MustContain(t, err.Error(), "requires human verification")
	testutil.MustContain(t, err.Error(), "shark_admin/verify/semantic_reasoning")
	// The gateway offers no verification page, so the refusal must not point at one.
	testutil.False(t, strings.Contains(err.Error(), "account list"), "refusal names a verification page: "+err.Error())
}

// A challenge refused before the stream opens arrives as an error body; it
// must park the account like the in-stream one instead of being retried.
func TestStatusErrorRecognisesAChallengeBody(t *testing.T) {
	body := `{"code":710022004,"data":{"extra":{"decision":"{\"from\":\"shark_admin\",\"type\":\"verify\",\"subtype\":\"slide\",\"detail\":\"d\"}"}}}`
	err := statusError(http.StatusForbidden, []byte(body))
	testutil.MustContain(t, err.Error(), "requires human verification")
	testutil.MustContain(t, statusError(http.StatusTooManyRequests, []byte(`{"code":710022004}`)).Error(), "status=429")
}

// The recorded challenge is handed to the SDK unchanged, with the device id
// and fingerprint the refused request presented; an answered turn forgets it.
func TestVerificationOffersTheRefusedChallenge(t *testing.T) {
	decision := `{"from":"shark_admin","type":"verify","subtype":"semantic_reasoning","detail":"d"}`
	var refusal map[string]any
	encoded, _ := json.Marshal(decision)
	testutil.NoError(t, json.Unmarshal([]byte(`{"error_code":710022004,"extra":{"decision":`+string(encoded)+`}}`), &refusal))
	acc := &store.Account{ID: 9101, AccountType: "doubao", DoubaoDeviceID: "7500000000000000003", DoubaoWebID: "7500000000000000004", DoubaoTeaUUID: "7500000000000000004", ClientCookie: `{"sessionid":"x","s_v_web_id":"verify_fp_1"}`}
	t.Cleanup(func() { clearChallenge(acc.ID) })

	_, ok := verification(acc)
	testutil.False(t, ok, "a challenge was offered before any refusal")
	noteChallenge(acc, upstreamStreamError(refusal))
	got, ok := verification(acc)
	testutil.True(t, ok, "the refused challenge was not offered")
	testutil.Equal(t, got.SDK, "bytedance_captcha")
	testutil.EqualAny(t, got.Params["verify_data"], decision)
	info := got.Params["info"].(map[string]any)
	testutil.EqualAny(t, info["did"], acc.DoubaoDeviceID)
	testutil.EqualAny(t, info["fp"], "verify_fp_1")

	// Without a stored device id every request sends a new one: nothing to bind.
	_, ok = verification(&store.Account{ID: acc.ID, AccountType: "doubao"})
	testutil.False(t, ok, "a challenge was offered for an unbound identity")

	clearChallenge(acc.ID)
	_, ok = verification(acc)
	testutil.False(t, ok, "a cleared challenge was still offered")
}

// A block the parser does not render is reported by layout only, and a text
// block is not.
func TestUnrenderedShapesNamesOnlyUnknownContent(t *testing.T) {
	shapes := map[string]int{}
	var frame map[string]any
	testutil.NoError(t, json.Unmarshal([]byte(`{"content":{"content_block":[
		{"block_type":10000,"content":{"text_block":{"text":"来啦"}}},
		{"block_type":10099,"content":{"image_card_block":{"images":[{"url":"https://img/x.png"}]}}}]}}`), &frame))
	blockShapes(frame, "STREAM_MSG_NOTIFY", shapes)
	summary := shapeSummary(unrenderedShapes(shapes))
	testutil.MustContain(t, summary, "block_type=10099")
	testutil.MustContain(t, summary, "image_card_block")
	testutil.MustNotContain(t, summary, "text_block")
	testutil.MustNotContain(t, summary, "img/x.png")
}

// The diagnostic bundle receives the chat stream as the upstream sent it, and
// the recorded request carries neither the cookie nor the CSRF token.
func TestChatStreamIsCapturedForDiagnostics(t *testing.T) {
	stream := "event: STREAM_MSG_NOTIFY\ndata: {\"content\":{\"content_block\":[{\"block_type\":10000,\"content\":{\"text_block\":{\"text\":\"来啦\"}}},{\"block_type\":10099,\"content\":{\"image_card_block\":{\"images\":[{\"url\":\"https://img/x.png\"}]}}}]}}\n\n"
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/chat/completion") {
			w.Header().Set("Content-Type", "text/event-stream")
			_, _ = io.WriteString(w, stream)
			return
		}
		_, _ = io.WriteString(w, `{"status_code":0,"downlink_body":{"create_conv_downlink_body":{"conversation_info":{"conversation_id":"conv-1"}}}}`)
	}))
	defer server.Close()
	acc := &store.Account{ID: 9103, AccountType: "doubao", ClientCookie: `{"sessionid":"secret-session","passport_csrf_token":"secret-csrf"}`, DoubaoDeviceID: "7500000000000000004", DoubaoWebID: "7500000000000000005"}
	client := NewFromAccount(acc, &config.Config{DoubaoBaseURL: server.URL, DoubaoRequestGapMS: 1})
	facts := map[string]string{}
	ctx, capture := debug.WithCapture(upstream.WithRouteObserver(context.Background(), func(k, v string) { facts[k] = v }), "doubao-capture-test")
	var answer strings.Builder
	err := client.SendRequestWithPayload(ctx, upstream.UpstreamRequest{Model: "doubao", Messages: []prompt.Message{{Role: "user", Content: prompt.MessageContent{Text: "我想看小猫猫"}}}},
		func(m upstream.SSEMessage) {
			if delta, ok := m.Event["delta"].(string); ok {
				answer.WriteString(delta)
			}
		}, nil)
	testutil.NoError(t, err)
	testutil.MustContain(t, answer.String(), "来啦")
	sections := map[string]string{}
	for _, section := range capture.Bundle().Sections {
		sections[section.Name] = section.Payload
	}
	testutil.MustContain(t, sections["upstream_001_response.txt"], "image_card_block")
	request := sections["upstream_001_request.json"]
	testutil.MustContain(t, request, "/chat/completion")
	testutil.MustNotContain(t, request, "secret-session")
	testutil.MustNotContain(t, request, "secret-csrf")
	testutil.Equal(t, facts[upstream.RouteSentModel], "0")
	testutil.Equal(t, facts[upstream.RouteModelStatus], "unreported")
	testutil.Equal(t, facts[upstream.RouteServedModel], "")
}

// Image-search results ride on a text block's meta_info, ahead of the text
// they illustrate. They are emitted where they arrive, once each, and the
// returned answer keeps that order.
func TestSearchImagesAreEmittedAheadOfTheText(t *testing.T) {
	info, _ := json.Marshal(map[string]any{"scene_type": 1, "media": []any{
		map[string]any{"type": 1, "image": map[string]any{"full_size_url": []any{"https://p5-flow-imagex-sign.byteimg.com/a.image?x-expires=1"}, "thumb_url": "https://p5-flow-imagex-sign.byteimg.com/a-thumb.image", "img_caption": "软萌[奶橘]"}},
		map[string]any{"type": 1, "image": map[string]any{"thumb_url": "https://p5-flow-imagex-sign.byteimg.com/b(1).image", "img_caption": ""}},
	}})
	images, _ := json.Marshal(map[string]any{"patch_op": []any{map[string]any{"patch_object": 1, "patch_type": 1, "patch_value": map[string]any{"content_block": []any{
		map[string]any{"block_type": 10000, "block_id": "b1", "content": map[string]any{"text_block": map[string]any{}}, "meta_info": []any{map[string]any{"type": 202, "info": string(info)}}},
	}}}}})
	text, _ := json.Marshal(map[string]any{"patch_op": []any{map[string]any{"patch_object": 1, "patch_type": 1, "patch_value": map[string]any{"content_block": []any{
		map[string]any{"block_type": 10000, "block_id": "b1", "patch_type": 1, "content": map[string]any{"text_block": map[string]any{"text": "\n\n奶橘来啦！"}}},
	}}}}})
	stream := "event: STREAM_CHUNK\ndata: " + string(images) + "\n\nevent: STREAM_CHUNK\ndata: " + string(images) + "\n\nevent: STREAM_CHUNK\ndata: " + string(text) + "\n\ndata: [DONE]\n\n"
	var deltas []string
	got, err := consumeStream(strings.NewReader(stream), func(delta string) { deltas = append(deltas, delta) })
	testutil.NoError(t, err)
	want := "![软萌奶橘](https://p5-flow-imagex-sign.byteimg.com/a.image?x-expires=1)\n" +
		"![image](https://p5-flow-imagex-sign.byteimg.com/b%281%29.image)\n" +
		"\n\n奶橘来啦！"
	testutil.Equal(t, got, want)
	testutil.Equal(t, strings.Join(deltas, ""), want)
	testutil.Equal(t, len(deltas), 3)
}

// An earlier answer's images reach the model as captions only: replaying their
// links led it to write image links with invented addresses. A user's own text
// is left as it was.
func TestHistoryImagesAreReplayedAsCaptions(t *testing.T) {
	answer := "来啦🥺\n![歪头奶橘](https://p5-flow-imagex-sign.byteimg.com/a.image?x-signature=s)\n![image](https://aka.doubaocdn.com/s/x)\n毛茸茸"
	got := renderPrompt(upstream.UpstreamRequest{Messages: []prompt.Message{
		{Role: "user", Content: prompt.MessageContent{Text: "看 ![我的猫](https://example.com/cat.png)"}},
		{Role: "assistant", Content: prompt.MessageContent{Text: answer}},
		{Role: "user", Content: prompt.MessageContent{Text: "可以"}},
	}})
	testutil.MustContain(t, got, "[图片：歪头奶橘]")
	testutil.MustContain(t, got, "[图片]\n毛茸茸")
	testutil.MustNotContain(t, got, "byteimg.com")
	testutil.MustNotContain(t, got, "doubaocdn.com")
	testutil.MustContain(t, got, "![我的猫](https://example.com/cat.png)")
}

func consumeChatStream(body io.Reader, emit, reasoning func(string)) (string, error) {
	return consumeConversationStream(body, nil, emit, reasoning)
}

func consumeStream(body io.Reader, emit func(string)) (string, error) {
	return consumeChatStream(body, emit, func(string) {})
}

func noteChallenge(acc *store.Account, err error) {
	noteChallengeForRequest(acc, acc, err)
}

func clearChallengeForIdentity(acc *store.Account) {
	clearChallengeForRequest(acc, acc)
}

func clearChallenge(accountID int64) {
	challenges.Lock()
	delete(challenges.byAccount, accountID)
	challenges.Unlock()
}

func TestIncompleteChatStreamNeverFinishesSuccessfully(t *testing.T) {
	for _, c := range []struct{ name, body, emitted string }{
		{"empty", "", ""},
		{"partial", "event: CHUNK_DELTA\ndata: {\"text\":\"partial\"}\n\n", "partial"},
		{"malformed_error", "event: CHUNK_DELTA\ndata: {\"text\":\"partial\"}\n\nevent: STREAM_ERROR\ndata: invalid\n\n", "partial"},
	} {
		t.Run(c.name, func(t *testing.T) {
			var emitted strings.Builder
			answer, err := consumeStream(strings.NewReader(c.body), func(v string) { emitted.WriteString(v) })
			if err == nil || answer != "" || emitted.String() != c.emitted {
				t.Fatalf("expected failure after exactly the available prefix: err=%v", err)
			}
			if c.name == "malformed_error" && !strings.Contains(err.Error(), "malformed Doubao stream error") {
				t.Fatalf("malformed error frame was not reported: %v", err)
			}
		})
	}
}
