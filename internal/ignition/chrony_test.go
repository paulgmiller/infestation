package ignition

import (
	"strings"
	"testing"

	"github.com/coreos/ignition/v2/config/v3_3/types"
)

func TestChronyProfile(t *testing.T) {
	for _, tc := range []struct{ arch, image string }{
		{"x86-64", "chrony-4.8-x86-64.raw"},
		{"aarch64", "chrony-4.8-arm64.raw"},
		{"azure", ""},
	} {
		t.Run(tc.arch, func(t *testing.T) {
			var doc types.Config
			chronyProfile(&doc, tc.arch, tc.arch == "azure")
			conf := profileScript(t, doc, "/etc/chrony/chrony.conf")
			if strings.Count(conf, " iburst\n") != 4 || strings.Contains(conf, "makestep") || strings.Contains(conf, "refclock") {
				t.Fatal("clock sources or slew policy differ from the common smear configuration")
			}
			found := false
			for _, f := range doc.Storage.Files {
				if f.Path == "/etc/extensions/chrony.raw" {
					found = true
					if !strings.HasSuffix(*f.Contents.Source, "/"+tc.image) || f.Contents.Verification.Hash == nil {
						t.Fatal("extension pin missing or wrong architecture")
					}
				}
			}
			if found != (tc.image != "") || (len(doc.Storage.Links) == 1) != found {
				t.Fatal("unexpected extension or service activation for provider")
			}
		})
	}
}
