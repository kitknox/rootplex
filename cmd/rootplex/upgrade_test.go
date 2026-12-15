package main

import (
	"strings"
	"testing"
)

func TestUpgradeVersions(t *testing.T) {
	for _, tc := range []struct {
		server, client string
		want           bool
	}{
		{"0.1.1", "0.1.2", true}, {"v0.9.9", "0.10.0", true}, {"1.0.0", "0.2.0", false},
		{"0.1.2", "0.1.2", false}, {"dev", "1.0.0", false}, {"1.0.0", "1.0.1-rc.1", false},
		{"0.1.1\x1b", "0.1.2", false},
	} {
		if olderRelease(tc.server, tc.client) != tc.want {
			t.Errorf("%s vs %s", tc.server, tc.client)
		}
	}
}

func TestUpgradeAdvice(t *testing.T) {
	for _, tc := range []struct{ path, tool, result, want string }{
		{"/opt/homebrew/Cellar/rootplex/0.1.2/bin/rootplex", "", "", "brew upgrade"},
		{"/usr/bin/rootplex", "dpkg-query", "rootplex: /usr/bin/rootplex", "apt install"},
		{"/usr/bin/rootplex", "rpm", "rootplex", "dnf"},
		{"/usr/bin/rootplex", "apk", "/usr/bin/rootplex is owned by rootplex-0.1.2", "APK"},
		{"/usr/bin/rootplex", "rpm", "another-package", "Standalone"},
		{"/usr/local/bin/rootplex", "", "", "Standalone"},
	} {
		got := upgradeAdvice(tc.path, func(name string, args ...string) string {
			if name == tc.tool {
				return tc.result
			}
			return ""
		})
		if !strings.Contains(got, tc.want) {
			t.Errorf("%s: %s", tc.path, got)
		}
	}
}
