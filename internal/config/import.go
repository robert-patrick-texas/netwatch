package config

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
	"netwatch/internal/domain"
)

// ImportDoc is a versioned bulk import document.
type ImportDoc struct {
	Version  int             `json:"version" yaml:"version"`
	Preview  bool            `json:"preview,omitempty" yaml:"preview,omitempty"`
	Monitors []ImportMonitor `json:"monitors,omitempty" yaml:"monitors,omitempty"`
	Groups   []ImportGroup   `json:"groups,omitempty" yaml:"groups,omitempty"`
}

// ImportMonitor is one monitor row (matched by name+target+type).
type ImportMonitor struct {
	Name             string            `json:"name" yaml:"name"`
	Type             domain.CheckType  `json:"type" yaml:"type"`
	Target           string            `json:"target" yaml:"target"`
	IPFamily         domain.IPFamily   `json:"ip_family,omitempty" yaml:"ip_family,omitempty"`
	Interval         string            `json:"interval,omitempty" yaml:"interval,omitempty"`
	Timeout          string            `json:"timeout,omitempty" yaml:"timeout,omitempty"`
	SpreadN          int               `json:"spread_n,omitempty" yaml:"spread_n,omitempty"`
	FailThreshold    int               `json:"fail_threshold,omitempty" yaml:"fail_threshold,omitempty"`
	RecoverThreshold int               `json:"recover_threshold,omitempty" yaml:"recover_threshold,omitempty"`
	Params           map[string]string `json:"params,omitempty" yaml:"params,omitempty"`
	Tags             []string          `json:"tags,omitempty" yaml:"tags,omitempty"`
	Group            string            `json:"group,omitempty" yaml:"group,omitempty"`
	Delete           bool              `json:"delete,omitempty" yaml:"delete,omitempty"`
}

// ImportGroup is a group row matched by name.
type ImportGroup struct {
	Name     string `json:"name" yaml:"name"`
	Parent   string `json:"parent,omitempty" yaml:"parent,omitempty"`
	Interval string `json:"interval,omitempty" yaml:"interval,omitempty"`
	Delete   bool   `json:"delete,omitempty" yaml:"delete,omitempty"`
}

// RowResult is per-row feedback.
type RowResult struct {
	Kind    string `json:"kind"` // monitor|group
	Key     string `json:"key"`
	Action  string `json:"action"` // create|update|delete|skip|error
	Message string `json:"message,omitempty"`
}

// ParseImport accepts JSON or YAML. It rejects a field it does not know,
// so a misspelled key is an error instead of a setting that is lost.
func ParseImport(raw []byte) (ImportDoc, error) {
	var doc ImportDoc
	trim := strings.TrimSpace(string(raw))
	if strings.HasPrefix(trim, "{") || strings.HasPrefix(trim, "[") {
		dec := json.NewDecoder(bytes.NewReader(raw))
		dec.DisallowUnknownFields()
		if err := dec.Decode(&doc); err != nil {
			return doc, err
		}
	} else {
		dec := yaml.NewDecoder(bytes.NewReader(raw))
		dec.KnownFields(true)
		if err := dec.Decode(&doc); err != nil && !errors.Is(err, io.EOF) {
			return doc, err
		}
	}
	if doc.Version == 0 {
		doc.Version = 1
	}
	if doc.Version != 1 {
		return doc, fmt.Errorf("unsupported import version %d", doc.Version)
	}
	return doc, nil
}

// MonitorKey is the match key of a monitor row: name, type and target.
func MonitorKey(name string, typ domain.CheckType, target string) string {
	return strings.TrimSpace(name) + "|" + string(typ) + "|" + strings.TrimSpace(target)
}

// ParseDuration reads a duration such as "30s". "" is 0: the default.
func ParseDuration(s string) (time.Duration, error) {
	if s == "" {
		return 0, nil
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, domain.Invalidf("%q is not a duration, such as 30s or 5m", s)
	}
	return d, nil
}

// RedactDoc returns a copy with the secrets redacted (for preview responses).
func RedactDoc(doc ImportDoc) ImportDoc {
	out := doc
	out.Monitors = make([]ImportMonitor, len(doc.Monitors))
	copy(out.Monitors, doc.Monitors)
	for i := range out.Monitors {
		out.Monitors[i].Params = domain.RedactSecrets(out.Monitors[i].Params)
		out.Monitors[i].Target = domain.RedactTarget(out.Monitors[i].Target)
	}
	return out
}
