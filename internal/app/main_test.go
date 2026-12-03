package app

import (
	"context"
	"errors"
	"os"
	"testing"
)

type noNFT struct{}

func (noNFT) Available() bool { return false }

func (noNFT) Run(context.Context, string, ...string) ([]byte, error) {
	return nil, errors.New("nft is off in tests")
}

func TestMain(m *testing.M) {
	hostNFT = noNFT{}
	os.Exit(m.Run())
}
