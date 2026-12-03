package auth

import (
	"context"
	"crypto/subtle"
	"time"

	"github.com/pquerna/otp"
	"github.com/pquerna/otp/totp"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	totpPeriod  = 30
	totpContext = "admin:totp"
)

type TOTPEnrollment struct {
	Secret string
	URI    string
}

func newTOTPKey(username string) (*otp.Key, error) {
	return totp.Generate(totp.GenerateOpts{
		Issuer:      "Ingrest",
		AccountName: username,
		Period:      totpPeriod,
		Digits:      otp.DigitsSix,
		Algorithm:   otp.AlgorithmSHA1,
	})
}

func matchTOTP(secret, code string, now time.Time) (int64, bool) {
	if len(code) != 6 {
		return 0, false
	}
	step := now.Unix() / totpPeriod
	for _, d := range []int64{0, -1, 1} {
		st := step + d
		want, err := totp.GenerateCodeCustom(secret, time.Unix(st*totpPeriod, 0), totp.ValidateOpts{
			Period: totpPeriod, Digits: otp.DigitsSix, Algorithm: otp.AlgorithmSHA1,
		})
		if err == nil && subtle.ConstantTimeCompare([]byte(want), []byte(code)) == 1 {
			return st, true
		}
	}
	return 0, false
}

func (s *Service) checkAdminTOTP(ctx context.Context, admin db.Admin, code string) (ok, replay bool, err error) {
	if !admin.TotpEnabled || admin.TotpSecret == nil {
		return false, false, nil
	}
	secret, err := s.box.Open(admin.TotpSecret, totpContext)
	if err != nil {
		return false, false, err
	}
	step, matched := matchTOTP(string(secret), code, time.Now())
	if !matched {
		return false, false, nil
	}
	n, err := s.st.Q.AdvanceTOTPStep(ctx, step)
	if err != nil {
		return false, false, err
	}
	return n == 1, n != 1, nil
}
