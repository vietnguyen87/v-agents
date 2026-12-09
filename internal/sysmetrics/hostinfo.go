package sysmetrics

import (
	"os/exec"
	"path/filepath"
	"strings"
)

// HostInfo implements api.HostInfo on the running host.
type HostInfo struct{}

// SSHHostKeyFingerprints runs `ssh-keygen -lf` on each /etc/ssh host public key; a key
// it cannot read is left out.
func (HostInfo) SSHHostKeyFingerprints() []string {
	var fps []string
	keys, _ := filepath.Glob("/etc/ssh/ssh_host_*_key.pub")
	for _, k := range keys {
		out, err := exec.Command("ssh-keygen", "-lf", k).Output()
		if err == nil {
			fps = append(fps, strings.TrimSpace(string(out)))
		}
	}
	return fps
}
