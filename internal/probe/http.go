package probe

import (
	"context"
	"fmt"
	"io"
	"net"
	"net/http"
	"strconv"
	"strings"
	"time"

	"netwatch/internal/domain"
)

// HTTPProbe performs HTTP(S) status checks.
type HTTPProbe struct {
	Client *http.Client
}

func NewHTTPProbe() *HTTPProbe {
	return &HTTPProbe{Client: &http.Client{
		Timeout: 10 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 5 {
				return fmt.Errorf("too many redirects")
			}
			// Do not forward Authorization on cross-host redirects.
			if len(via) > 0 && via[0].URL.Host != req.URL.Host {
				req.Header.Del("Authorization")
			}
			return nil
		},
	}}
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
	url := spec.Target
	if !strings.Contains(url, "://") {
		url = "http://" + url
	}
	req, err := http.NewRequestWithContext(ctx, method, url, nil)
	if err != nil {
		obs.Outcome = domain.OutcomeError
		obs.Message = err.Error()
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		return obs, nil
	}
	if h := spec.Params["header"]; h != "" {
		// format: Name:Value
		if i := strings.IndexByte(h, ':'); i > 0 {
			req.Header.Set(strings.TrimSpace(h[:i]), strings.TrimSpace(h[i+1:]))
		}
	}
	wantStatus := 200
	if s := spec.Params["expect_status"]; s != "" {
		wantStatus, _ = strconv.Atoi(s)
	}

	resp, err := p.Client.Do(req)
	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome = domain.OutcomeTimeout
			obs.Timeouts = 1
		} else {
			obs.Outcome = domain.OutcomeError
		}
		obs.Message = err.Error()
		return obs, nil
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	obs.HTTPStatus = resp.StatusCode
	if host := req.URL.Hostname(); host != "" {
		if ips, err := net.DefaultResolver.LookupIPAddr(ctx, host); err == nil && len(ips) > 0 {
			obs.ResolvedIP = ips[0].IP.String()
		}
	}
	obs.RTTsNs = []int64{obs.ElapsedNs}
	obs.OK = 1
	if resp.StatusCode != wantStatus {
		obs.OK = 0
		obs.Outcome = domain.OutcomeFail
		obs.Message = fmt.Sprintf("status %d want %d", resp.StatusCode, wantStatus)
		return obs, nil
	}
	if kw := spec.Params["expect_keyword"]; kw != "" {
		if !strings.Contains(string(body), kw) {
			obs.OK = 0
			obs.Outcome = domain.OutcomeFail
			obs.Message = "keyword not found"
			return obs, nil
		}
	}
	obs.Outcome = domain.OutcomeOK
	return obs, nil
}

func isTimeout(err error) bool {
	if ne, ok := err.(net.Error); ok && ne.Timeout() {
		return true
	}
	return strings.Contains(err.Error(), "context deadline exceeded")
}
