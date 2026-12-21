package probe

import (
	"context"
	"crypto/tls"
	"fmt"
	"net"
	"strconv"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/netutil"
)

// TLSProbe checks TLS handshake and certificate expiry.
type TLSProbe struct{}

func NewTLSProbe() *TLSProbe { return &TLSProbe{} }

func (p *TLSProbe) Type() domain.CheckType { return domain.CheckTLS }

func (p *TLSProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{MonitorID: spec.MonitorID, StartedAt: time.Now().UTC(), Sent: 1}
	addr := netutil.JoinHostPort(spec.Target, "443")
	host := netutil.HostOf(addr)
	d := net.Dialer{}
	raw, err := d.DialContext(ctx, "tcp", addr)
	if err != nil {
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome, obs.Timeouts = domain.OutcomeTimeout, 1
		} else {
			obs.Outcome, obs.Message = domain.OutcomeFail, err.Error()
		}
		return obs, nil
	}
	cfg := &tls.Config{ServerName: host, MinVersion: tls.VersionTLS12}
	if spec.Params["insecure"] == "1" {
		cfg.InsecureSkipVerify = true
	}
	conn := tls.Client(raw, cfg)
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	if err := conn.HandshakeContext(ctx); err != nil {
		obs.FinishedAt = time.Now().UTC()
		obs.ElapsedNs = time.Since(startMono).Nanoseconds()
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome, obs.Timeouts = domain.OutcomeTimeout, 1
		} else {
			obs.Outcome = domain.OutcomeFail
		}
		obs.Message = err.Error()
		return obs, nil
	}
	state := conn.ConnectionState()
	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	obs.RTTsNs = []int64{obs.ElapsedNs}
	obs.OK = 1
	if ra, ok := raw.RemoteAddr().(*net.TCPAddr); ok {
		obs.ResolvedIP = ra.IP.String()
	}

	warnDays := 14
	if v := spec.Params["warn_days"]; v != "" {
		if n, err := strconv.Atoi(v); err == nil && n > 0 {
			warnDays = n
		}
	}
	if len(state.PeerCertificates) == 0 {
		obs.Outcome = domain.OutcomeFail
		obs.Message = "no peer certificates"
		obs.OK, obs.RTTsNs = 0, nil
		return obs, nil
	}
	cert := state.PeerCertificates[0]
	left := time.Until(cert.NotAfter)
	obs.Message = fmt.Sprintf("not_after=%s left=%s", cert.NotAfter.UTC().Format(time.RFC3339), left.Round(time.Hour))
	if left <= 0 {
		obs.Outcome = domain.OutcomeFail
		obs.OK, obs.RTTsNs = 0, nil
		obs.Message = "certificate expired: " + obs.Message
		return obs, nil
	}
	if left < time.Duration(warnDays)*24*time.Hour {
		obs.Outcome = domain.OutcomeDegraded
		return obs, nil
	}
	obs.Outcome = domain.OutcomeOK
	return obs, nil
}
