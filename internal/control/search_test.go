package control

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/nekopass/nekopass/internal/store"
)

func TestSearchGuards(t *testing.T) {
	for _, tc := range []struct {
		body string
		want int
	}{
		{`{"admin":true,"query":"example"}`, 403},
		{`{"query":" x "}`, 400},
		{`{"query":"   "}`, 400},
		{`{"query":"台"}`, 400},
		{`{"query":"hello","user_id":2}`, 400},
		{`{"query":"` + strings.Repeat("a", 101) + `"}`, 400},
	} {
		r := httptest.NewRequest("POST", "/api/v1/search", strings.NewReader(tc.body))
		r = withIdentity(r, store.User{ID: 1}, ModuleFeatures{})
		w := httptest.NewRecorder()
		new(Server).search(w, r)
		if w.Code != tc.want {
			t.Errorf("%s: got %d, want %d", tc.body, w.Code, tc.want)
		}
	}
}
