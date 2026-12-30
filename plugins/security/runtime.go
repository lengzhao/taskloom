package security

import (
	"context"
	"encoding/json"
	"regexp"
	"time"

	"github.com/lengzhao/taskloom/cap/authorization"
	capcommand "github.com/lengzhao/taskloom/cap/command"
	"github.com/lengzhao/taskloom/cap/fault"
	"github.com/lengzhao/taskloom/cap/identity"
	"github.com/lengzhao/taskloom/cap/record"
	"github.com/lengzhao/taskloom/runtime/command"
)

var optionID = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._:/+@-]{0,159}$`)

func validChoice(v authorization.RuntimeChoice) bool {
	if v.Runtime == "" {
		return v.Host == "" && v.Model == "" && v.Effort == ""
	}
	return (v.Host == "" || optionID.MatchString(v.Host)) && optionID.MatchString(v.Runtime) && (v.Model == "" || optionID.MatchString(v.Model)) && (v.Effort == "" || v.Model != "" && optionID.MatchString(v.Effort))
}
func (s *Service) SetRuntime(ctx context.Context, token, key, subject string, v authorization.RuntimeChoice, version int64) error {
	if !validChoice(v) || version < 0 || subject == "" {
		return fault.Input(fault.CodeInvalid, "Runtime")
	}
	req := capcommand.Request{Token: token, Key: key, Operation: "agent.runtime", Resource: subject}
	_, err := command.Run(ctx, s.d.Commands, req, struct {
		Subject string
		Choice  authorization.RuntimeChoice
		Version int64
	}{subject, v, version}, func(tx context.Context, p identity.Principal) ([]byte, error) {
		ok, e := s.d.Members.UpdateRuntime(tx, p.Tenant, subject, v, version)
		if e != nil {
			return nil, e
		}
		if !ok {
			return nil, fault.Conflict(fault.CodeVersionChanged)
		}
		return nil, s.d.Events.AppendEvent(tx, record.Event{Tenant: p.Tenant, Resource: subject, Kind: record.EventAccessChanged})
	})
	return err
}
func (s *Service) ReportRuntime(ctx context.Context, token, key, subject, report string, version int64) error {
	var obs struct {
		Model, Effort   string
		Models, Efforts []string
		Confirmed       *bool
		Probe           bool
		Reason          string
	}
	if version < 1 || len(report) > 16384 || json.Unmarshal([]byte(report), &obs) != nil || obs.Confirmed == nil || (obs.Reason != "" && obs.Reason != "binding" && obs.Reason != "unsupported") {
		return fault.Input(fault.CodeInvalid, "Report")
	}
	for _, value := range append(append(obs.Models, obs.Efforts...), obs.Model, obs.Effort) {
		if value != "" && !optionID.MatchString(value) {
			return fault.Input(fault.CodeInvalid, "Report")
		}
	}
	req := capcommand.Request{Token: token, Key: key, Operation: "agent.runtime.report", Resource: subject}
	_, err := command.Run(ctx, s.d.Commands, req, struct {
		Report  string
		Version int64
	}{report, version}, func(tx context.Context, a identity.Principal) ([]byte, error) {
		value := authorization.RuntimeObservation{Model: obs.Model, Effort: obs.Effort, Models: obs.Models, Efforts: obs.Efforts, Confirmed: *obs.Confirmed, Probe: obs.Probe, Reason: obs.Reason, ObservedAt: time.Now().UTC().Format(time.RFC3339)}
		ok, e := s.d.Members.ReportRuntime(tx, a.Tenant, a.ID, value, version)
		if e != nil {
			return nil, e
		}
		if !ok {
			return nil, fault.Conflict(fault.CodeVersionChanged)
		}
		return nil, nil
	})
	return err
}
