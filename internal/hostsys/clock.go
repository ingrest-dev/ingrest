package hostsys

import (
	"os"
	"path/filepath"

	"golang.org/x/sys/unix"
)

const (
	timeError = 5
	staUnsync = 0x0040
)

var (
	timeUnits    = []string{"systemd-timesyncd.service", "chrony.service", "chronyd.service", "ntpsec.service", "ntp.service", "openntpd.service"}
	timeUnitDirs = []string{"/etc/systemd/system", "/usr/lib/systemd/system", "/lib/systemd/system"}
)

func ClockSynced() (bool, error) {
	var tx unix.Timex
	state, err := unix.Adjtimex(&tx)
	if err != nil {
		return false, err
	}
	return state != timeError && tx.Status&staUnsync == 0, nil
}

func TimeServiceInstalled() bool {
	return timeServiceIn(timeUnitDirs)
}

func timeServiceIn(dirs []string) bool {
	for _, d := range dirs {
		for _, u := range timeUnits {
			if _, err := os.Stat(filepath.Join(d, u)); err == nil {
				return true
			}
		}
	}
	return false
}
