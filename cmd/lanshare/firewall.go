// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"fmt"
	"strings"
)

const ruleName = "LANShare"

// firewallSystem is what the firewall step needs from Windows. The command
// lines are netsh's arguments, already quoted.
type firewallSystem struct {
	// show returns netsh's listing; an error when there is no such rule.
	show     func(args string) (string, error)
	elevated bool
	// run and runAs run netsh once per command line, in order; an error of
	// any but the last is ignored (there may be nothing to delete).
	run   func(commands []string) error // as this user
	runAs func(commands []string) error // asks for administrator rights, once
	// ruleFor is the program path the last added rule allows, "" if unknown;
	// setRuleFor records it.
	ruleFor    func() string
	setRuleFor func(program string)
	// refused is the program path for which the user said no, "" if none.
	refused  func() string
	remember func(program string) // "" forgets
}

// errRefusedBefore: the user declined earlier; do not ask or tell again.
var errRefusedBefore = errors.New("the firewall rule was declined earlier")

func showRuleArgs() string {
	return `advfirewall firewall show rule name="` + ruleName + `" verbose`
}

// addRuleArgs allows everything inbound to the program (the page's TCP port and
// mDNS) on Private networks only.
func addRuleArgs(program string) string {
	return `advfirewall firewall add rule name="` + ruleName + `" dir=in action=allow program="` +
		program + `" profile=private enable=yes`
}

// deleteRulesArgs removes every inbound rule for the program, including the
// Block rules Windows adds when its own prompt is dismissed: a Block rule beats
// an Allow rule.
func deleteRulesArgs(program string) string {
	return `advfirewall firewall delete rule name=all dir=in program="` + program + `"`
}

// ruleCommands deletes old inbound rules for the program, then adds ours.
func ruleCommands(program string) []string {
	return []string{deleteRulesArgs(program), addRuleArgs(program)}
}

func isASCII(s string) bool {
	return !strings.ContainsFunc(s, func(r rune) bool { return r > 127 })
}

// hasRule reports whether a rule for program exists. netsh prints paths in the
// console code page, so a path beyond ASCII is matched by what LANShare
// recorded when it added the rule.
func hasRule(listing, program, recorded string) bool {
	if !isASCII(program) {
		return strings.EqualFold(recorded, program)
	}
	return strings.Contains(strings.ToLower(listing), strings.ToLower(program))
}

// ensureFirewall adds the rule unless it exists. retry asks again even if the
// user declined before.
func ensureFirewall(program string, sys firewallSystem, retry bool) error {
	if listing, err := sys.show(showRuleArgs()); err == nil && hasRule(listing, program, sys.ruleFor()) {
		sys.remember("")
		return nil
	}
	var err error
	if sys.elevated {
		err = sys.run(ruleCommands(program))
	} else {
		if !retry && strings.EqualFold(sys.refused(), program) {
			return errRefusedBefore
		}
		err = sys.runAs(ruleCommands(program))
	}
	if err != nil {
		sys.remember(program)
		return fmt.Errorf("adding the firewall rule: %w", err)
	}
	sys.remember("")
	sys.setRuleFor(program)
	return nil
}

// firewallHelp tells the user what to allow by hand.
func firewallHelp(program string) string {
	return "LANShare could not add a Windows Firewall rule, so other devices may not reach it.\n\n" +
		"If Windows Security asks about LANShare, tick \"Private networks\" and click \"Allow access\".\n\n" +
		"Otherwise open Windows Security > Firewall & network protection > Allow an app through firewall, " +
		"and allow this program on Private networks:\n" + program + "\n\n" +
		"Your Wi-Fi must be a Private network: Settings > Network & internet > Wi-Fi > " +
		"your network's properties > Private network."
}
