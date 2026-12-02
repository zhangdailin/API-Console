package store

import (
	"encoding/json"
	"reflect"
	"testing"
	"time"

	"orchids-api/internal/testutil"
)

func TestDoubaoSessionPatchOnlyChangesCookieAndVersion(t *testing.T) {
	s, _ := newDoubaoIdentityTestStore(t)
	acc := doubaoIdentityTestAccount()
	testutil.NoError(t, s.CreateAccount(t.Context(), acc))
	before, err := s.GetAccount(t.Context(), acc.ID)
	testutil.NoError(t, err)
	if err := s.UpdateDoubaoSession(t.Context(), acc.ID, DoubaoSessionPatch{Expected: DoubaoSessionVersion(before), CookieChanged: true, Cookie: `{"sessionid":"synthetic-rotated"}`}); err != nil {
		t.Fatal(err)
	}
	after, err := s.GetAccount(t.Context(), acc.ID)
	testutil.NoError(t, err)
	expected := before.Clone()
	expected.ClientCookie, expected.UpdatedAt = after.ClientCookie, after.UpdatedAt
	testutil.True(t, reflect.DeepEqual(expected, after), "cookie commit changed unrelated state")
	if err := s.UpdateDoubaoSession(t.Context(), acc.ID, DoubaoSessionPatch{Expected: DoubaoSessionVersion(before), Rejected: true, ObservedAt: time.Now().AddDate(10, 0, 0)}); err == nil {
		t.Fatal("obsolete cookie generation accepted")
	}
}

func TestDoubaoObservationIsPrivateAndCloneIsolated(t *testing.T) {
	acc := doubaoIdentityTestAccount()
	acc.DoubaoSessionUpdate = &DoubaoSessionObservation{Expected: DoubaoSessionVersion(acc), Healthy: true, ObservedAt: time.Now()}
	clone := acc.Clone()
	clone.DoubaoSessionUpdate.Healthy = false
	testutil.True(t, acc.DoubaoSessionUpdate.Healthy, "clone shares observation")
	raw, err := json.Marshal(acc)
	testutil.NoError(t, err)
	var decoded Account
	testutil.NoError(t, json.Unmarshal(raw, &decoded))
	testutil.False(t, decoded.DoubaoSessionUpdate != nil, "write intent leaked through JSON")
	if err := json.Unmarshal([]byte(`{"DoubaoSessionUpdate":{"Healthy":true},"doubao_session_update":{"Healthy":true}}`), &decoded); err != nil || decoded.DoubaoSessionUpdate != nil {
		t.Fatal("JSON injected a private write intent")
	}
}

func TestDoubaoSessionVersionAndInvalidPatches(t *testing.T) {
	acc := doubaoIdentityTestAccount()
	acc.ClientCookie = `{"b":"two","a":"one"}`
	clone := acc.Clone()
	clone.ClientCookie, clone.Name, clone.Enabled = `{"a":"one", "b":"two"}`, "new admin name", true
	testutil.False(t, DoubaoSessionVersion(acc) != DoubaoSessionVersion(clone), "canonical cookie version changed for an unrelated edit")
	clone.DoubaoDeviceID = "new-device"
	testutil.False(t, DoubaoSessionVersion(acc) == DoubaoSessionVersion(clone), "identity rotation retained session version")
	var absent *Store
	testutil.False(t, absent.UpdateDoubaoSession(t.Context(), 1, DoubaoSessionPatch{}) == nil, "missing store accepted update")
	s, _ := newDoubaoIdentityTestStore(t)
	testutil.False(t, s.UpdateDoubaoSession(t.Context(), 1, DoubaoSessionPatch{}) == nil, "missing session evidence accepted")
}
