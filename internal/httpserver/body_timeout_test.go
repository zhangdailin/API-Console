package httpserver

import (
	"bufio"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"orchids-api/internal/testutil"
)

// Exercise the server's real request-body deadline, including a complete JSON
// value whose declared body has not finished arriving. Neither failure may be
// mislabeled as malformed JSON or reach generation.
func TestJSONBodyReadTimeoutIsNotInvalidJSON(t *testing.T) {
	for _, decode := range []bool{false, true} {
		for _, prefix := range []string{"", `{"model":"m"}`} {
			t.Run(fmt.Sprintf("decode=%t/prefix=%d", decode, len(prefix)), func(t *testing.T) {
				var generations atomic.Int32
				server := httptest.NewUnstartedServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					if decode {
						var value map[string]any
						if !DecodeJSONBodyLimit(w, r, &value, 0) {
							return
						}
					} else if _, err := ReadJSONBodyLimit(w, r, 50<<20); err != nil {
						return
					}
					generations.Add(1)
					w.WriteHeader(http.StatusNoContent)
				}))
				server.Config.ReadHeaderTimeout = time.Second
				server.Config.ReadTimeout = 100 * time.Millisecond
				server.Start()
				defer server.Close()
				conn, err := net.DialTimeout("tcp", server.Listener.Addr().String(), time.Second)
				testutil.NoError(t, err)
				defer conn.Close()
				testutil.NoError(t, conn.SetDeadline(time.Now().Add(3*time.Second)))
				// Withhold the final byte just as an incomplete upload would.
				_, err = fmt.Fprintf(conn, "POST /cline/v1/responses HTTP/1.1\r\nHost: localhost\r\nContent-Type: application/json\r\nContent-Length: %d\r\nConnection: close\r\n\r\n%s", len(prefix)+1, prefix)
				testutil.NoError(t, err)
				response, err := http.ReadResponse(bufio.NewReader(conn), nil)
				testutil.NoError(t, err)
				defer response.Body.Close()
				body, err := io.ReadAll(response.Body)
				testutil.NoError(t, err)
				var envelope struct {
					Error struct {
						Code    string `json:"code"`
						Message string `json:"message"`
					} `json:"error"`
				}
				testutil.NoError(t, json.Unmarshal(body, &envelope))
				if response.StatusCode != http.StatusRequestTimeout || envelope.Error.Code != "timeout" || envelope.Error.Message != "request body read timed out" {
					t.Fatalf("timeout response = %d %s", response.StatusCode, body)
				}
				testutil.False(t, generations.Load() != 0, "incomplete upload reached generation")
			})
		}
	}
}
