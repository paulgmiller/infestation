package ignition

import (
	_ "embed"
	"fmt"

	"github.com/coreos/ignition/v2/config/v3_3/types"
)

//go:embed files/chrony.conf
var chronyConfig []byte

//go:embed files/clock-status
var clockStatus []byte

const chronyVersion = "4.8"

func chronyProfile(doc *types.Config, arch string, azure bool) {
	doc.Storage.Files = append(doc.Storage.Files, File("/etc/chrony/chrony.conf", chronyConfig, 0644), File("/opt/infestation/clock-status", clockStatus, 0755))
	doc.Systemd.Units = append(doc.Systemd.Units, types.Unit{Name: "systemd-timesyncd.service", Mask: ptr(true)})
	// Enable through a wants link because Ignition runs before the extension's
	// unit file is available. Azure already enables its native OEM chronyd.
	if azure {
		return
	}
	assetArch := "x86-64"
	digest := "8d3c99a98668aff249dea212b9638bbb089a68a2cb728e9bbc383abb92b4b4a2d3a1766b630f2f12812aa1106ee992b5bd8789a82cdc8c2d55653ee54c2cc985"
	if arch == "aarch64" || arch == "arm64" {
		assetArch = "arm64"
		digest = "6738cff98b8915ce6ebe84ea33b1beb54c88d3624ec0d7cef87df2924a797134e305badb7946fec097281f9850c05c97c436b17eb98dcfb9ff796142140be007"
	}
	source := fmt.Sprintf("https://extensions.flatcar.org/extensions/chrony-%s-%s.raw", chronyVersion, assetArch)
	doc.Storage.Files = append(doc.Storage.Files, types.File{Node: types.Node{Path: "/etc/extensions/chrony.raw", Overwrite: ptr(true)}, FileEmbedded1: types.FileEmbedded1{Mode: ptr(0644), Contents: types.Resource{Source: &source, Verification: types.Verification{Hash: ptr("sha512-" + digest)}}}})
	doc.Storage.Links = append(doc.Storage.Links, types.Link{Node: types.Node{Path: "/etc/systemd/system/multi-user.target.wants/chronyd.service", Overwrite: ptr(true)}, LinkEmbedded1: types.LinkEmbedded1{Target: ptr("/usr/lib/systemd/system/chronyd.service")}})
}
