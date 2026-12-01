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

func (l *Limiter) UpdateRule(rule *panel.Rules) error {
	if rule == nil {
		l.Rules.Store(&RuleSnapshot{})
		return nil
	}
	domainRules := make([]*regexp.Regexp, len(rule.Regexp))
	for i := range rule.Regexp {
		re, err := regexp.Compile(rule.Regexp[i])
		if err != nil {
			return err
		}
		domainRules[i] = re
	}
	protocolRules := make([]string, len(rule.Protocol))
	copy(protocolRules, rule.Protocol)

	l.Rules.Store(&RuleSnapshot{
		DomainRules:   domainRules,
		ProtocolRules: protocolRules,
	})
	return nil
}
