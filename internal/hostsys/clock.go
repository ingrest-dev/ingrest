package hostsys

import "golang.org/x/sys/unix"

const (
	timeError = 5
	staUnsync = 0x0040
)

func ClockSynced() (bool, error) {
	var tx unix.Timex
	state, err := unix.Adjtimex(&tx)
	if err != nil {
		return false, err
	}
	return state != timeError && tx.Status&staUnsync == 0, nil
}
