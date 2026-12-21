package probe

import (
	"bufio"
	"context"
	"fmt"
	"net"
	"strings"
	"time"

	"netwatch/internal/domain"
	"netwatch/internal/netutil"
)

// SSHProbe checks TCP reachability and optional SSH banner (no auth by default).
type SSHProbe struct{}

func NewSSHProbe() *SSHProbe { return &SSHProbe{} }

func (p *SSHProbe) Type() domain.CheckType { return domain.CheckSSH }

func (p *SSHProbe) Check(ctx context.Context, spec domain.MonitorSpec) (domain.Observation, error) {
	startMono := time.Now()
	obs := domain.Observation{MonitorID: spec.MonitorID, StartedAt: time.Now().UTC(), Sent: 1}
	addr := netutil.JoinHostPort(spec.Target, "22")
	d := net.Dialer{}
	conn, err := d.DialContext(ctx, "tcp", addr)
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
	defer conn.Close()
	if deadline, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(deadline)
	}
	br := bufio.NewReader(conn)
	line, err := br.ReadString('\n')
	obs.FinishedAt = time.Now().UTC()
	obs.ElapsedNs = time.Since(startMono).Nanoseconds()
	if err != nil {
		if ctx.Err() != nil || isTimeout(err) {
			obs.Outcome, obs.Timeouts = domain.OutcomeTimeout, 1
		} else {
			obs.Outcome = domain.OutcomeFail
		}
		obs.Message = "banner read: " + err.Error()
		return obs, nil
	}
	banner := strings.TrimSpace(line)
	obs.Message = banner
	if !strings.HasPrefix(banner, "SSH-") {
		obs.Outcome = domain.OutcomeFail
		obs.Message = "unexpected banner: " + banner
		return obs, nil
	}
	if expect := spec.Params["expect_banner"]; expect != "" && !strings.Contains(banner, expect) {
		obs.Outcome = domain.OutcomeFail
		obs.Message = fmt.Sprintf("banner %q missing %q", banner, expect)
		return obs, nil
	}
	obs.OK = 1
	obs.RTTsNs = []int64{obs.ElapsedNs}
	obs.Outcome = domain.OutcomeOK
	return obs, nil
}
