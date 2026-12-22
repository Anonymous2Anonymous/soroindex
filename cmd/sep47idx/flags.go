package main

import (
	"flag"
	"fmt"
	"io"
	"sort"

	"github.com/Soroban-CII/soroindex/internal/config"
	"github.com/Soroban-CII/soroindex/internal/store"
)

// flagProbe is the stderr commandFlags hands a command. newFlagSet records
// every flag set it builds into the probe, so shell completion and the
// docs/cli.md check read the flags a command really parses instead of a
// second list that could drift from them.
type flagProbe struct {
	sets []*flag.FlagSet
}

// Write discards the usage text -h prints: only the recorded sets matter.
func (*flagProbe) Write(p []byte) (int, error) { return len(p), nil }

// commandFlags returns the flag set the named command defines. It runs the
// command with -h: every command defines its flags, parses, and returns on
// flag.ErrHelp before it reads configuration, opens a database or makes a
// network call, which is also what `make man` relies on.
func commandFlags(name string) (*flag.FlagSet, error) {
	cmd, ok := commands[name]
	if !ok {
		return nil, fmt.Errorf("unknown command %q", name)
	}
	probe := &flagProbe{}
	if code := cmd.run([]string{"-h"}, io.Discard, probe); code != exitOK {
		return nil, fmt.Errorf("%s -h exited %d", name, code)
	}
	if len(probe.sets) != 1 {
		return nil, fmt.Errorf("%s built %d flag sets with newFlagSet, want exactly 1", name, len(probe.sets))
	}
	return probe.sets[0], nil
}

// flagInfo is one flag as completion and the docs need it.
type flagInfo struct {
	Name    string
	Usage   string
	Default string
	// Bool flags take no value: --json, not --json true.
	Bool bool
	// Values lists the accepted values of an enumerated flag, nil when the
	// value is free-form.
	Values []string
}

// enumValues maps a flag name to its accepted values. Each slice comes from
// the code that validates the flag, so completion offers exactly what the
// command accepts. TestEnumFlagsAreTheValidatedSets checks the mapping.
func enumValues(name string) []string {
	switch name {
	case "network":
		return config.NetworkNames()
	case "tier":
		return store.Tiers()
	case "kind":
		return store.Kinds()
	}
	return nil
}

// listFlags returns fs's flags in name order.
func listFlags(fs *flag.FlagSet) []flagInfo {
	var out []flagInfo
	fs.VisitAll(func(f *flag.Flag) {
		info := flagInfo{Name: f.Name, Usage: f.Usage, Default: f.DefValue, Values: enumValues(f.Name)}
		if b, ok := f.Value.(interface{ IsBoolFlag() bool }); ok && b.IsBoolFlag() {
			info.Bool = true
		}
		out = append(out, info)
	})
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })
	return out
}
