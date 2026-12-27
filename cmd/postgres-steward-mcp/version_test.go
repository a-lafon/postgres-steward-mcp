package main

import (
	"runtime/debug"
	"testing"

	"github.com/a-lafon/postgres-steward-mcp/internal/test"
)

func TestEffectiveVersion(t *testing.T) {
	built := func(version string, settings ...debug.BuildSetting) *debug.BuildInfo {
		return &debug.BuildInfo{Main: debug.Module{Version: version}, Settings: settings}
	}
	for _, tt := range []struct {
		ldflags string
		info    *debug.BuildInfo // nil when the binary holds none
		want    string
	}{
		{"1.2.3", built("v9.9.9"), "1.2.3"},
		{"dev", built("v0.1.0"), "v0.1.0"},
		{"dev", built("(devel)"), "dev"},
		{"dev", built(""), "dev"},
		{"dev", nil, "dev"},
		{"dev", built("v0.0.0-20261021160720-fff1aaa1354d+dirty", debug.BuildSetting{Key: "vcs.revision", Value: "fff1aaa"}), "dev"}, // a checkout
	} {
		read := func() (*debug.BuildInfo, bool) { return tt.info, tt.info != nil }
		test.Equal(t, effectiveVersion(tt.ldflags, read), tt.want, tt.info)
	}
}
