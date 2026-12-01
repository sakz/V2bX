package limiter

import (
	"regexp"

	"github.com/InazumaV/V2bX/api/panel"
)

type RuleSnapshot struct {
	DomainRules   []*regexp.Regexp
	ProtocolRules []string
}

func (l *Limiter) CheckDomainRule(destination string) (reject bool) {
	snap := l.Rules.Load()
	if snap == nil {
		return false
	}
	for i := range snap.DomainRules {
		if snap.DomainRules[i].MatchString(destination) {
			return true
		}
	}
	return false
}

func (l *Limiter) CheckProtocolRule(protocol string) (reject bool) {
	snap := l.Rules.Load()
	if snap == nil {
		return false
	}
	for i := range snap.ProtocolRules {
		if snap.ProtocolRules[i] == protocol {
			return true
		}
	}
	return false
}

// CompileRules builds an immutable rule snapshot. It returns an error instead
// of panicking when a panel-supplied regexp is invalid, so callers can reject
// the new rules before touching a running node.
func CompileRules(rule *panel.Rules) (*RuleSnapshot, error) {
	if rule == nil {
		return &RuleSnapshot{}, nil
	}
	domainRules := make([]*regexp.Regexp, len(rule.Regexp))
	for i := range rule.Regexp {
		re, err := regexp.Compile(rule.Regexp[i])
		if err != nil {
			return nil, err
		}
		domainRules[i] = re
	}
	protocolRules := make([]string, len(rule.Protocol))
	copy(protocolRules, rule.Protocol)
	return &RuleSnapshot{
		DomainRules:   domainRules,
		ProtocolRules: protocolRules,
	}, nil
}

// SetRules publishes a pre-compiled snapshot.
func (l *Limiter) SetRules(snap *RuleSnapshot) {
	if snap == nil {
		snap = &RuleSnapshot{}
	}
	l.Rules.Store(snap)
}

func (l *Limiter) UpdateRule(rule *panel.Rules) error {
	snap, err := CompileRules(rule)
	if err != nil {
		return err
	}
	l.SetRules(snap)
	return nil
}
