package httpx_test

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/BABAR-TAHSEEN55/daypay/internal/platform/httpx"
)

func TestJSONDecode(t *testing.T) {

	tests := []struct {
		name   string
		body   string
		status int
		want   string
	}{
		{"valid", `{"amount":500}`, 200, ""},
		{"empty", ``, 400, "body must not be empty"},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {

				var in struct {
					Amount int64 `json:"amount"`
				}
				if err := httpx.DecodeJSON(w, r, &in); err != nil {
					httpx.Error(w, r, err)
					return
				}
				httpx.WriteJSON(w, r, tt.status, in)
			})

			rr := httptest.NewRecorder()
			h.ServeHTTP(rr, httptest.NewRequest("POST", "/", strings.NewReader(tt.body)))

			if rr.Code != tt.status {
				t.Fatalf("status = %d, want %d: %s", rr.Code, tt.status, rr.Body)
			}
			if tt.status != 200 {
				if got := decodeError(t, rr).Error.Message; got != tt.want {
					t.Errorf("message = %q, want %q", got, tt.want)
				}
			}
		})
	}

}
