package testutil

import (
	"net/http"
	"net/http/httptest"
)

// RecordResponse invokes a handler synchronously against a recorder.
func RecordResponse(request *http.Request, serve http.HandlerFunc) *httptest.ResponseRecorder {
	response := httptest.NewRecorder()
	serve(response, request)
	return response
}
