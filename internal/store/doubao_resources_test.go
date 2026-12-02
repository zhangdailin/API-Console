package store

import (
	"bytes"
	"context"
	"errors"
	"testing"

	"orchids-api/internal/testutil"
)

func TestDoubaoFileMetadataStaysSmallAndUsesTheSameLifetime(t *testing.T) {
	s, _ := newDoubaoIdentityTestStore(t)
	rs := s
	ctx := context.Background()
	owner, id := "fixture-owner", "fixture-file"
	file := DoubaoFile{ID: id, Name: "notes.txt", CreatedAt: 123, Data: bytes.Repeat([]byte("x"), 16384)}
	testutil.NoError(t, s.SaveDoubaoFile(ctx, owner, file))
	key := rs.digestKey("doubao:file:", owner, id)
	if n := rs.client.StrLen(ctx, key+":meta").Val(); n == 0 || n > 1024 {
		t.Fatalf("unexpected metadata payload length: %d", n)
	}
	if ttl := rs.client.TTL(ctx, key+":meta").Val(); ttl != rs.client.TTL(ctx, key).Val() {
		t.Fatal("metadata and body expire at different times")
	}
	if _, err := s.GetDoubaoFileMetadata(ctx, "other-owner", id); !errors.Is(err, ErrNoRows) {
		t.Fatalf("foreign lookup: %v", err)
	}
	// A metadata lookup uses the sidecar even if loading the full body would fail.
	body, err := rs.client.Get(ctx, key).Result()
	testutil.NoError(t, err)
	testutil.NoError(t, rs.client.Set(ctx, key, "unreadable fixture", DoubaoFileTTL).Err())
	if got, err := s.GetDoubaoFileMetadata(ctx, owner, id); err != nil || got != file.Metadata() {
		t.Fatalf("metadata: %+v, %v", got, err)
	}
	testutil.NoError(t, rs.client.Set(ctx, key, body, DoubaoFileTTL).Err())
	// Older versions write a body without a sidecar.
	testutil.NoError(t, rs.client.Del(ctx, key+":meta").Err())
	if got, err := s.GetDoubaoFileMetadata(ctx, owner, id); err != nil || got != file.Metadata() {
		t.Fatalf("legacy metadata: %+v, %v", got, err)
	}
	testutil.NoError(t, s.DeleteDoubaoFile(ctx, owner, id))
	testutil.NoError(t, s.SaveDoubaoFile(ctx, owner, file))
	testutil.NoError(t, s.DeleteDoubaoFile(ctx, owner, id))
	if n := rs.client.Exists(ctx, key, key+":meta").Val(); n != 0 {
		t.Fatalf("%d file records remain", n)
	}
}
