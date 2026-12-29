package api_test

import (
	"bytes"
	"context"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"netwatch/internal/app"
	"netwatch/internal/auth"
	"netwatch/internal/domain"
)

type route struct {
	method, path, body string
	need               string // public, read, write, admin
}

// routes holds one request for each route of the API, and the role that
// docs/PARITY.md gives it. A new route needs a row here.
func routes(mid string) []route {
	return []route{
		{"GET", "/api/v1/health", "", "public"},
		{"GET", "/api/v1/ready", "", "public"},
		{"GET", "/metrics", "", "public"},
		{"GET", "/api/v1/metrics", "", "public"},
		{"GET", "/api/v1/public/status/none", "", "public"},
		{"GET", "/status/none", "", "public"},
		{"GET", "/", "", "public"},
		{"GET", "/app.js", "", "public"},
		{"GET", "/styles.css", "", "public"},

		{"GET", "/api/v1/me", "", "read"},
		{"GET", "/api/v1/status", "", "read"},
		{"GET", "/api/v1/events", "", "read"},
		{"GET", "/api/v1/monitors", "", "read"},
		{"GET", "/api/v1/monitors/" + mid, "", "read"},
		{"GET", "/api/v1/monitors/" + mid + "/config", "", "read"},
		{"GET", "/api/v1/monitors/" + mid + "/availability", "", "read"},
		{"GET", "/api/v1/monitors/" + mid + "/buckets", "", "read"},
		{"GET", "/api/v1/monitors/" + mid + "/incidents", "", "read"},
		{"GET", "/api/v1/groups", "", "read"},
		{"GET", "/api/v1/notify/channels", "", "read"},
		{"GET", "/api/v1/status-pages", "", "read"},

		{"POST", "/api/v1/monitors", `{"name":"n","type":"tcp","target":"127.0.0.1:9"}`, "write"},
		{"POST", "/api/v1/monitors/" + mid + "/check", "", "write"},
		{"POST", "/api/v1/monitors/" + mid + "/pause", "", "write"},
		{"POST", "/api/v1/monitors/" + mid + "/resume", "", "write"},
		{"POST", "/api/v1/monitors/" + mid + "/maintenance?duration=5m", "", "write"},
		{"PATCH", "/api/v1/monitors/" + mid, `{"name":"n2"}`, "write"},
		{"DELETE", "/api/v1/monitors/" + mid, "", "write"},
		{"POST", "/api/v1/groups", `{"name":"g"}`, "write"},
		{"PATCH", "/api/v1/groups/none", `{"name":"g2"}`, "write"},
		{"DELETE", "/api/v1/groups/none", "", "write"},

		{"GET", "/api/v1/tokens", "", "admin"},
		{"POST", "/api/v1/tokens", `{"name":"t","role":"viewer"}`, "admin"},
		{"POST", "/api/v1/tokens/none/revoke", "", "admin"},
		{"POST", "/api/v1/notify/channels", `{"name":"c","type":"webhook","params":{"url":"http://127.0.0.1:9/"}}`, "admin"},
		{"POST", "/api/v1/status-pages", `{"slug":"s","title":"S"}`, "admin"},
		{"DELETE", "/api/v1/status-pages/none", "", "admin"},
		{"POST", "/api/v1/import?preview=1", "monitors: []\n", "admin"},
	}
}

// cancelOnFlush ends the request at its first flush, so an SSE handler
// sends one event and returns.
type cancelOnFlush struct {
	*httptest.ResponseRecorder
	cancel context.CancelFunc
}

func (c cancelOnFlush) Flush() {
	c.ResponseRecorder.Flush()
	c.cancel()
}

// do sends one request.
func do(h http.Handler, rt route, header map[string]string) *httptest.ResponseRecorder {
	req := httptest.NewRequest(rt.method, rt.path, bytes.NewBufferString(rt.body))
	req.RemoteAddr = "192.0.2.50:40000"
	for k, v := range header {
		req.Header.Set(k, v)
	}
	ctx, cancel := context.WithCancel(req.Context())
	defer cancel()
	rec := httptest.NewRecorder()
	h.ServeHTTP(cancelOnFlush{rec, cancel}, req.WithContext(ctx))
	return rec
}

func allows(role domain.Role, need string) bool {
	switch need {
	case "public":
		return true
	case "read":
		return role.CanRead()
	case "write":
		return role.CanWrite()
	default:
		return role.CanAdmin()
	}
}

func TestAccessControlOnEveryRoute(t *testing.T) {
	srv, svc, st := setupAPI(t)
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckTCP, Target: "127.0.0.1:9"})
	if err != nil {
		t.Fatal(err)
	}
	a := &auth.Auther{Store: st}
	secrets := map[domain.Role]string{}
	for _, role := range []domain.Role{domain.RoleViewer, domain.RoleOperator, domain.RoleAdmin} {
		_, s, err := a.CreateToken(ctx, string(role), role)
		if err != nil {
			t.Fatal(err)
		}
		secrets[role] = s
	}
	h := srv.Handler()
	tested := map[string]bool{}
	for _, rt := range routes(string(m.ID)) {
		_, pattern := srv.Mux.Handler(httptest.NewRequest(rt.method, rt.path, nil))
		tested[pattern] = true
		rec := do(h, rt, nil)
		if rt.need == "public" {
			if rec.Code == 401 || rec.Code == 403 {
				t.Errorf("%s %s is public but refused: %d", rt.method, rt.path, rec.Code)
			}
		} else {
			if rec.Code != 401 {
				t.Errorf("%s %s without token: want 401, got %d", rt.method, rt.path, rec.Code)
			}
			// The route itself refuses a request with no role, should one get past auth.
			if rec := do(srv.Mux, rt, nil); rec.Code != 403 {
				t.Errorf("%s %s with no role: want 403, got %d", rt.method, rt.path, rec.Code)
			}
		}
		for role, secret := range secrets {
			rec := do(h, rt, map[string]string{"Authorization": "Bearer " + secret})
			refused := rec.Code == 401 || rec.Code == 403
			if allows(role, rt.need) == refused {
				t.Errorf("%s %s as %s: got %d (need %s) body=%s", rt.method, rt.path, role, rec.Code, rt.need, rec.Body.String())
			}
		}
	}
	for _, p := range srv.Patterns() {
		if !tested[p] {
			t.Errorf("no access test for %q: add a request for it to routes()", p)
		}
	}
}

func TestMeTellsTheRole(t *testing.T) {
	srv, _, st := setupAPI(t)
	for _, role := range []domain.Role{domain.RoleViewer, domain.RoleOperator, domain.RoleAdmin} {
		_, secret, err := (&auth.Auther{Store: st}).CreateToken(context.Background(), string(role), role)
		if err != nil {
			t.Fatal(err)
		}
		rec := do(srv.Handler(), route{method: "GET", path: "/api/v1/me"}, map[string]string{"Authorization": "Bearer " + secret})
		if want := `{"role":"` + string(role) + `"}`; rec.Code != 200 || strings.TrimSpace(rec.Body.String()) != want {
			t.Errorf("as %s: got %d %s, want %s", role, rec.Code, rec.Body.String(), want)
		}
	}
}

func TestCrossSiteWritesRefused(t *testing.T) {
	srv, svc, st := setupAPI(t)
	ctx := context.Background()
	m, err := svc.AddMonitor(ctx, app.AddMonitorRequest{Name: "m", Type: domain.CheckTCP, Target: "127.0.0.1:9"})
	if err != nil {
		t.Fatal(err)
	}
	_, secret, err := (&auth.Auther{Store: st}).CreateToken(ctx, "a", domain.RoleAdmin)
	if err != nil {
		t.Fatal(err)
	}
	h := srv.Handler()
	for _, rt := range routes(string(m.ID)) {
		if rt.method == "GET" {
			continue
		}
		for site, refused := range map[string]bool{"cross-site": true, "same-site": true, "same-origin": false, "none": false} {
			rec := do(h, rt, map[string]string{"Authorization": "Bearer " + secret, "Sec-Fetch-Site": site})
			if (rec.Code == 403) != refused {
				t.Errorf("%s %s from %s: got %d", rt.method, rt.path, site, rec.Code)
			}
		}
		// An old browser sends no Sec-Fetch-Site, but Origin. The test's Host is example.com.
		for origin, refused := range map[string]bool{"https://example.net": true, "null": true, "https://example.com": false} {
			rec := do(h, rt, map[string]string{"Authorization": "Bearer " + secret, "Origin": origin})
			if (rec.Code == 403) != refused {
				t.Errorf("%s %s with Origin %s: got %d", rt.method, rt.path, origin, rec.Code)
			}
		}
	}
}
