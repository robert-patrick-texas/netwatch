package probe

import (
	"context"
	"net"
	"time"

	"netwatch/internal/domain"
)

// TCPProbe checks TCP connect.
type TCPProbe struct{}

func NewTCPProbe() *TCPProbe { return &TCPProbe{} }

func (p *TCPProbe) Type() domain.CheckType { return domain.CheckTCP }

func (p *TCPProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{
		MonitorID: spec.MonitorID,
		StartedAt: time.Now().UTC(),
		Sent:      1,
	}
	var d net.Dialer
	conn, err := d.DialContext(ctx, "tcp", spec.Target)
	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome = domain.OutcomeTimeout
			obs.Timeouts = 1
		} else {
			obs.Outcome = domain.OutcomeFail
			obs.Message = err.Error()
		}
		return obs, nil
	}
	if ra, ok := conn.RemoteAddr().(*net.TCPAddr); ok {
		obs.ResolvedIP = ra.IP.String()
	}
	_ = conn.Close()
	obs.OK = 1
	obs.RTTsNs = []int64{obs.ElapsedNs}
	obs.Outcome = domain.OutcomeOK
	return obs, nil
}
