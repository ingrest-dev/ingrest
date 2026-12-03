//go:build vm

package vm

import (
	"os"
	"testing"
)

func TestMain(m *testing.M) {
	code := m.Run()
	if shared != nil {
		shared.pullCover(nextSharedName())
		shared.close()
	}
	os.Exit(code)
}
