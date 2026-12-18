package doubao

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net/http"
	"strconv"
	"time"

	"orchids-api/internal/util"
)

const deleteConversationPath = "/im/conversation/batch_del_user_conv"

type temporaryConversation struct {
	localID, id string
	conflict    bool
}

// Only the ACK for this exact local creation can authorize deletion. Never
// take a conversation ID from caller input, message content or a cached dialog.
func (t *temporaryConversation) acknowledge(event map[string]any) {
	ack, _ := event["ack_client_meta"].(map[string]any)
	local, _ := ack["local_conversation_id"].(string)
	id, _ := ack["conversation_id"].(string)
	n, err := strconv.ParseUint(id, 10, 64)
	if local == "" || local != t.localID || err != nil || n == 0 || strconv.FormatUint(n, 10) != id || t.id != "" && t.id != id {
		t.conflict = true
		return
	}
	t.id = id
}

// Bound delayed and in-flight work together. The request-local client and
// final cookie jar are exclusively owned by cleanup after the stream ends.
var cleanupSlots = make(chan struct{}, 64)

func (c *Client) scheduleCleanup(jar cookieJar, t *temporaryConversation) {
	if t.conflict || t.id == "" || c.dialogIdentity == nil || c.dialogIdentity.scope != "" {
		return
	}
	select {
	case cleanupSlots <- struct{}{}:
	default:
		slog.Warn("Doubao temporary conversation cleanup at capacity", "account_id", c.acc.ID)
		return
	}
	time.AfterFunc(800*time.Millisecond, func() {
		defer func() { <-cleanupSlots }()
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if !c.deleteTemporary(ctx, jar, t.id) {
			slog.Warn("Doubao temporary conversation cleanup failed", "account_id", c.acc.ID)
		}
	})
}

func (c *Client) deleteTemporary(ctx context.Context, jar cookieJar, id string) bool {
	body, _ := json.Marshal(map[string]any{
		"cmd": 4171, "sequence_id": util.RandomUUID(), "channel": 2, "version": "1",
		"uplink_body": map[string]any{
			"batch_delete_user_conversation_uplink_body": map[string]any{
				"conversation_id": []string{id}, "delete_all": false, "conversation_type": 3,
			},
		},
	})
	target := c.baseURL() + deleteConversationPath + "?" + c.commonQuery(c.acc, fingerprintQuery(jar))
	resp, err := c.doJSON(ctx, http.MethodPost, target, body, jar, false, "application/json; encoding=utf-8", "")
	if err != nil {
		return false
	}
	defer resp.Body.Close()
	var result struct {
		StatusCode *int `json:"status_code"`
	}
	const limit = 64 << 10
	raw, err := io.ReadAll(io.LimitReader(resp.Body, limit+1))
	return resp.StatusCode/100 == 2 && err == nil && len(raw) <= limit &&
		json.Unmarshal(raw, &result) == nil && result.StatusCode != nil && *result.StatusCode == 0
}
