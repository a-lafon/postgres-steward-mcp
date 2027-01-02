package main

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestHelpPrintsUsageAndExitsZero(t *testing.T) {
	for args, want := range map[string]string{"--help": usage, "-h": usage, "-help": usage, "check --help": checkUsage, "check -h": checkUsage} {
		var out, errOut bytes.Buffer
		code := run(context.Background(), strings.Fields(args), func(string) string { return "" }, &out, &errOut)
		if code != 0 || errOut.Len() != 0 || out.String() != want {
			t.Errorf("%s: code %d, stdout %q, stderr %q", args, code, out.String(), errOut.String())
		}
	}
}

func TestUsageListsEveryFlag(t *testing.T) {
	for _, name := range append(registeredFlags(t), "help") {
		if !strings.Contains(usage, "--"+name) {
			t.Errorf("flag --%s is not in the usage text", name)
		}
	}
}
