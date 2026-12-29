package probe

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptrace"
	"net/url"
	"strconv"
	"strings"
	"sync/atomic"
	"time"

	"netwatch/internal/buildinfo"
	"netwatch/internal/domain"
	"netwatch/internal/netutil"
)

// HTTPProbe performs HTTP(S) status checks.
type HTTPProbe struct {
	Client *http.Client
}

// headerKey carries the name of the monitor's custom header to CheckRedirect.
type headerKey struct{}

func NewHTTPProbe() *HTTPProbe {
	// No Timeout here: the context carries the monitor's own.
	return &HTTPProbe{Client: &http.Client{CheckRedirect: checkRedirect}}
}

// userAgent names netwatch to the target. Some sites refuse Go's default name
// with 403, and a site that is up would then count as down.
func userAgent() string { return buildinfo.Name + "/" + buildinfo.Version }

// checkRedirect follows at most 5 redirects. On a redirect to another host
// (or port), or from https to http, it drops the credentials: Authorization,
// Cookie and the monitor's custom header, which may hold an API key.
func checkRedirect(req *http.Request, via []*http.Request) error {
	if len(via) >= 5 {
		return fmt.Errorf("too many redirects")
	}
	if len(via) > 0 && (via[0].URL.Host != req.URL.Host || (via[0].URL.Scheme == "https" && req.URL.Scheme != "https")) {
		req.Header.Del("Authorization")
		req.Header.Del("Cookie")
		if name, ok := req.Context().Value(headerKey{}).(string); ok && name != "" {
			req.Header.Del(name)
			if req.Header.Get("User-Agent") == "" { // the custom header was the name itself
				req.Header.Set("User-Agent", userAgent())
			}
		}
	}
	return nil
}

func (p *HTTPProbe) Type() domain.CheckType { return domain.CheckHTTP }

func (p *HTTPProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{
		MonitorID:      spec.MonitorID,
		StartedAt:      time.Now().UTC(),
		Sent:           1,
		NeverAttempted: 0,
	}
	method := spec.Params["method"]
	if method == "" {
		method = http.MethodGet
	}
	var bodyReader io.Reader
	if b := spec.Params["body"]; b != "" {
		bodyReader = bytes.NewBufferString(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, netutil.HTTPURL(spec.Target), bodyReader)
	if err != nil {
		obs.Outcome = domain.OutcomeError
		obs.Message = err.Error()
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}
	req.Header.Set("User-Agent", userAgent())
	if h := spec.Params["header"]; h != "" {
		// format: Name:Value
		if i := strings.IndexByte(h, ':'); i > 0 {
			name := strings.TrimSpace(h[:i])
			req.Header.Set(name, strings.TrimSpace(h[i+1:]))
			req = req.WithContext(context.WithValue(req.Context(), headerKey{}, name))
		}
	}
	// Record the address the final connection used, not a fresh DNS answer.
	var remoteIP atomic.Value
	req = req.WithContext(httptrace.WithClientTrace(req.Context(), &httptrace.ClientTrace{
		GotConn: func(info httptrace.GotConnInfo) {
			if a, ok := info.Conn.RemoteAddr().(*net.TCPAddr); ok {
				remoteIP.Store(a.IP.String())
			}
		},
	}))
	if a := spec.Params["authorization"]; a != "" {
		req.Header.Set("Authorization", a)
	}
	if ct := spec.Params["content_type"]; ct != "" {
		req.Header.Set("Content-Type", ct)
	}
	wantStatus := 200
	if s := spec.Params["expect_status"]; s != "" {
		n, err := strconv.Atoi(s)
		if err != nil || n < 100 || n > 999 {
			obs.Outcome = domain.OutcomeError
			obs.Message = fmt.Sprintf("bad expect_status %q", s)
			obs.FinishedAt = time.Now().UTC()
			obs.ElapsedNs = time.Since(startMono).Nanoseconds()
			return obs, nil
		}
		wantStatus = n
	}

	resp, err := p.Client.Do(req)
	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome = domain.OutcomeTimeout
			obs.Timeouts = 1
		} else {
			// Refused, unresolvable, bad certificate, too many redirects:
			// the target failed, as in the TCP and TLS probes.
			obs.Outcome = domain.OutcomeFail
		}
		obs.Message = requestError(req, err)
		return obs, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	obs.HTTPStatus = resp.StatusCode
	if ip, ok := remoteIP.Load().(string); ok {
		obs.ResolvedIP = ip
	}
	// RTTs are for successful checks only; OK and RTTsNs are set at the end.
	if resp.StatusCode != wantStatus {
		obs.Outcome = domain.OutcomeFail
		obs.Message = fmt.Sprintf("status %d want %d", resp.StatusCode, wantStatus)
		return obs, nil
	}
	if kw := spec.Params["expect_keyword"]; kw != "" {
		if !strings.Contains(string(body), kw) {
			obs.Outcome = domain.OutcomeFail
			obs.Message = "keyword not found"
			return obs, nil
		}
	}
	if path := spec.Params["expect_json_path"]; path != "" {
		want := spec.Params["expect_json_value"]
		got, ok := jsonPathString(body, path)
		if !ok {
			obs.Outcome = domain.OutcomeFail
			obs.Message = "json path not found: " + path
			return obs, nil
		}
		if want != "" && got != want {
			obs.Outcome = domain.OutcomeFail
			obs.Message = fmt.Sprintf("json %s=%q want %q", path, got, want)
			return obs, nil
		}
	}
	obs.OK = 1
	obs.RTTsNs = []int64{obs.ElapsedNs}
	obs.Outcome = domain.OutcomeOK
	return obs, nil
}

// requestError says why the request failed, the cause first. It leaves out the
// URL, which every client shows beside it, but names the server that a redirect
// led to.
func requestError(req *http.Request, err error) string {
	var failed *url.Error
	if !errors.As(err, &failed) {
		return err.Error()
	}
	text := failed.Err.Error()
	if at, err := url.Parse(failed.URL); err == nil && (at.Scheme != req.URL.Scheme || at.Host != req.URL.Host) {
		text += " (after a redirect to " + at.Scheme + "://" + at.Host + ")"
	}
	return text
}

// jsonPathString supports dotted paths like "status" or "data.ok" on JSON objects.
func jsonPathString(raw []byte, path string) (string, bool) {
	var v any
	if err := json.Unmarshal(raw, &v); err != nil {
		return "", false
	}
	cur := v
	for _, part := range strings.Split(path, ".") {
		m, ok := cur.(map[string]any)
		if !ok {
			return "", false
		}
		cur, ok = m[part]
		if !ok {
			return "", false
		}
	}
	switch t := cur.(type) {
	case string:
		return t, true
	case float64:
		if t == float64(int64(t)) {
			return strconv.FormatInt(int64(t), 10), true
		}
		return strconv.FormatFloat(t, 'f', -1, 64), true
	case bool:
		return strconv.FormatBool(t), true
	case nil:
		return "null", true
	default:
		b, err := json.Marshal(t)
		if err != nil {
			return "", false
		}
		return string(b), true
	}
}

func isTimeout(err error) bool {
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return true
	}
	return strings.Contains(err.Error(), "context deadline exceeded")
}
