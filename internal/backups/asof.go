package backups

import (
	"context"
	"time"

	"github.com/ingrest-dev/ingrest/internal/backups/rclone"
)

func (v storageView) s3Remote() rclone.Remote {
	c, sec := v.cfg, v.secret
	r := rclone.Remote{Name: rclone.RemoteName(v.id), Type: "s3", Options: map[string]string{
		"provider":          "Other",
		"endpoint":          c.Endpoint,
		"access_key_id":     sec.AccessKey,
		"secret_access_key": sec.SecretKey,
		"no_check_bucket":   "true",
	}}
	if c.Region != "" {
		r.Options["region"] = c.Region
	}
	if c.VHost {
		r.Options["force_path_style"] = "false"
	}
	if !v.asOf.IsZero() {
		r.Options["version_at"] = v.asOf.UTC().Format(time.RFC3339)
	}
	return r
}

func (s *Service) viewAt(v storageView, at time.Time) (storageView, error) {
	if at.IsZero() {
		return v, nil
	}
	if v.kind != KindS3 || !v.cfg.Protected {
		return v, invalid("at", "only protected S3 storages keep earlier versions")
	}
	if at.After(s.now()) {
		return v, invalid("at", "the time is in the future")
	}
	v.asOf = at.UTC().Truncate(time.Second)
	return v, nil
}

func (s *Service) checkAt(ctx context.Context, storageID string, at time.Time) error {
	if at.IsZero() {
		return nil
	}
	_, v, err := s.loadStorage(ctx, storageID)
	if err != nil {
		return err
	}
	_, err = s.viewAt(v, at)
	return err
}
