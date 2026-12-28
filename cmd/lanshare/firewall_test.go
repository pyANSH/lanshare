// SPDX-License-Identifier: MIT

package main

import (
	"errors"
	"strings"
	"testing"
)

const program = `C:\Program Files\LANShare\LANShare.exe`

type fakeFirewall struct {
	listing  string // "" means no rule
	fail     error
	ran      []string
	elevated []string
	memory   string
	ruleFor  string
}

func (f *fakeFirewall) system(admin bool) firewallSystem {
	return firewallSystem{
		elevated: admin,
		show: func(string) (string, error) {
			if f.listing == "" {
				return "No rules match the specified criteria.", errors.New("exit 1")
			}
			return f.listing, nil
		},
		run:        func(a []string) error { f.ran = append(f.ran, strings.Join(a, " | ")); return f.fail },
		runAs:      func(a []string) error { f.elevated = append(f.elevated, strings.Join(a, " | ")); return f.fail },
		refused:    func() string { return f.memory },
		remember:   func(p string) { f.memory = p },
		ruleFor:    func() string { return f.ruleFor },
		setRuleFor: func(p string) { f.ruleFor = p },
	}
}

func TestFirewallCommands(t *testing.T) {
	want := `advfirewall firewall add rule name="LANShare" dir=in action=allow program="` + program +
		`" profile=private enable=yes`
	if got := addRuleArgs(program); got != want {
		t.Fatal(got)
	}
	if !strings.Contains(showRuleArgs(), `show rule name="LANShare"`) {
		t.Fatal(showRuleArgs())
	}
	for _, part := range []string{"Allow access", "Private", program} {
		if !strings.Contains(firewallHelp(program), part) {
			t.Error("help lacks", part)
		}
	}
}

func TestFirewallRuleExists(t *testing.T) {
	f := &fakeFirewall{listing: "Program:  " + strings.ToUpper(program), memory: program}
	if err := ensureFirewall(program, f.system(false), false); err != nil || f.elevated != nil || f.memory != "" {
		t.Fatal(err, f)
	}
}

func TestFirewallAddsForAMovedProgram(t *testing.T) {
	f := &fakeFirewall{listing: `Program:  D:\old\LANShare.exe`}
	if err := ensureFirewall(program, f.system(false), false); err != nil || len(f.elevated) != 1 || f.ran != nil {
		t.Fatal(err, f)
	}
}

func TestFirewallElevatedRunsDirectly(t *testing.T) {
	f := &fakeFirewall{}
	if err := ensureFirewall(program, f.system(true), false); err != nil || len(f.ran) != 1 || f.elevated != nil {
		t.Fatal(err, f)
	}
}

func TestFirewallRefusalIsRememberedPerProgram(t *testing.T) {
	no := errors.New("cancelled")
	f := &fakeFirewall{fail: no}
	sys := f.system(false)
	if err := ensureFirewall(program, sys, false); !errors.Is(err, no) || f.memory != program {
		t.Fatal(err, f)
	}
	if err := ensureFirewall(program, sys, false); err != errRefusedBefore || len(f.elevated) != 1 {
		t.Fatal("asked again", err, f)
	}
	if err := ensureFirewall(program, sys, true); !errors.Is(err, no) || len(f.elevated) != 2 {
		t.Fatal("retry did not ask", err, f)
	}
	f.fail = nil
	if err := ensureFirewall(`D:\new\LANShare.exe`, sys, false); err != nil || f.memory != "" {
		t.Fatal(err, f)
	}
}

func TestFirewallNonASCIIPathMatchesRecordedRule(t *testing.T) {
	jorg := `C:\Users\Jörg\LANShare.exe`
	f := &fakeFirewall{listing: `Program:  C:\Users\J?rg\LANShare.exe`, ruleFor: jorg}
	if err := ensureFirewall(jorg, f.system(false), false); err != nil || f.elevated != nil {
		t.Fatal(err, f)
	}
	moved := `C:\Users\Jörg\Desktop\LANShare.exe`
	if err := ensureFirewall(moved, f.system(false), false); err != nil || len(f.elevated) != 1 || f.ruleFor != moved {
		t.Fatal("moved non-ASCII install not re-added", err, f)
	}
}

func TestFirewallDeletesOldInboundRulesFirst(t *testing.T) {
	f := &fakeFirewall{}
	if err := ensureFirewall(program, f.system(false), false); err != nil || len(f.elevated) != 1 {
		t.Fatal(err, f)
	}
	want := deleteRulesArgs(program) + " | " + addRuleArgs(program)
	if f.elevated[0] != want {
		t.Fatalf("got %q", f.elevated[0])
	}
	if !strings.Contains(deleteRulesArgs(program), `delete rule name=all dir=in program="`+program+`"`) {
		t.Fatal(deleteRulesArgs(program))
	}
	if f.ruleFor != program {
		t.Fatal("rule path not recorded", f.ruleFor)
	}
}
