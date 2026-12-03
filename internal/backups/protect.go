package backups

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/aws/aws-sdk-go-v2/aws"
	"github.com/aws/aws-sdk-go-v2/service/s3"
	"github.com/aws/aws-sdk-go-v2/service/s3/types"
	"github.com/aws/smithy-go"
	"github.com/google/uuid"

	"github.com/ingrest-dev/ingrest/internal/store/db"
)

const (
	ProtectionOK     = "ok"
	ProtectionFailed = "failed"
	ProtectionError  = "error"

	ProblemVersioningOff   = "versioning_off"
	ProblemVersionDelete   = "version_delete_allowed"
	ProblemSettingsWrite   = "settings_writable"
	ProblemExpiresCurrent  = "expires_current"
	ProblemNoHistoryLimit  = "no_history_limit"
	ProblemNoMultipartStop = "no_multipart_abort"
	ProblemNoPermission    = "no_permission"

	protectDir     = ".ingrest-protect/"
	protectEvery   = 24 * time.Hour
	protectTimeout = 2 * time.Minute
	hiddenPagesMax = 100
)

type BackupStorageProtection struct {
	State         string                    `json:"state" enum:"ok,failed,error" doc:"ok: the storage key cannot destroy history; failed: see problems; error: the check did not finish"`
	HistoryDays   int                       `json:"history_days,omitempty" doc:"Days the bucket keeps hidden versions before it purges them; 0: no such rule, history is kept forever"`
	HiddenBytes   int64                     `json:"hidden_bytes" doc:"Bytes of hidden (noncurrent) versions under the storage prefix; billed like live data"`
	HiddenPartial bool                      `json:"hidden_partial,omitempty" doc:"The listing stopped early: hidden_bytes is a lower bound"`
	Problems      []BackupProtectionProblem `json:"problems"`
	Error         string                    `json:"error,omitempty"`
	CheckedAt     time.Time                 `json:"checked_at"`
}

type BackupProtectionProblem struct {
	Code    string `json:"code" enum:"versioning_off,version_delete_allowed,settings_writable,expires_current,no_history_limit,no_multipart_abort,no_permission"`
	Detail  string `json:"detail,omitempty" doc:"What was refused or allowed, e.g. the S3 permission"`
	Blocker bool   `json:"blocker" doc:"The storage is not protected while this stays"`
}

func (p *BackupStorageProtection) add(code, detail string, blocker bool) {
	p.Problems = append(p.Problems, BackupProtectionProblem{Code: code, Detail: detail, Blocker: blocker})
}

func (p *BackupStorageProtection) settle() {
	switch {
	case p.Error != "":
		p.State = ProtectionError
	case slices.ContainsFunc(p.Problems, func(x BackupProtectionProblem) bool { return x.Blocker }):
		p.State = ProtectionFailed
	default:
		p.State = ProtectionOK
	}
}

func apiCode(err error) string {
	var ae smithy.APIError
	if errors.As(err, &ae) {
		return ae.ErrorCode()
	}
	return ""
}

func denied(err error) bool {
	if err == nil {
		return false
	}
	switch apiCode(err) {
	case "AccessDenied", "Forbidden", "MethodNotAllowed", "NotImplemented", "ObjectLocked":
		return true
	}
	var st interface{ HTTPStatusCode() int }
	return errors.As(err, &st) && (st.HTTPStatusCode() == http.StatusForbidden || st.HTTPStatusCode() == http.StatusMethodNotAllowed || st.HTTPStatusCode() == http.StatusNotImplemented)
}

func refusedRead(err error) bool {
	if apiCode(err) == "AccessDenied" {
		return true
	}
	var st interface{ HTTPStatusCode() int }
	return errors.As(err, &st) && st.HTTPStatusCode() == http.StatusForbidden
}

type s3Protect struct {
	*s3Store
	out *BackupStorageProtection
}

func checkS3Protection(ctx context.Context, st *s3Store, now time.Time) BackupStorageProtection {
	ctx, cancel := context.WithTimeout(ctx, protectTimeout)
	defer cancel()
	out := BackupStorageProtection{Problems: []BackupProtectionProblem{}, CheckedAt: now}
	c := s3Protect{s3Store: st, out: &out}
	if err := c.run(ctx); err != nil {
		out.Error = err.Error()
	}
	out.settle()
	return out
}

func (c s3Protect) run(ctx context.Context) error {
	bucket := aws.String(c.bucket)
	ver, err := c.client.GetBucketVersioning(ctx, &s3.GetBucketVersioningInput{Bucket: bucket})
	switch {
	case refusedRead(err):
		c.out.add(ProblemNoPermission, "s3:GetBucketVersioning", true)
		return nil
	case err != nil:
		return fmt.Errorf("read versioning: %w", err)
	case ver.Status != types.BucketVersioningStatusEnabled:
		c.out.add(ProblemVersioningOff, "", true)
		return nil
	}
	life, lifeErr := c.client.GetBucketLifecycleConfiguration(ctx, &s3.GetBucketLifecycleConfigurationInput{Bucket: bucket})
	hasLife := lifeErr == nil
	switch {
	case hasLife:
		c.lifecycle(life.Rules)
	case apiCode(lifeErr) == "NoSuchLifecycleConfiguration":
		c.lifecycle(nil)
	case refusedRead(lifeErr):
		c.out.add(ProblemNoPermission, "s3:GetLifecycleConfiguration", true)
	default:
		return fmt.Errorf("read lifecycle: %w", lifeErr)
	}
	if err := c.versionDelete(ctx); err != nil {
		return err
	}
	var writable []string
	if _, err := c.client.PutBucketVersioning(ctx, &s3.PutBucketVersioningInput{Bucket: bucket, VersioningConfiguration: &types.VersioningConfiguration{Status: types.BucketVersioningStatusEnabled}}); err == nil {
		writable = append(writable, "s3:PutBucketVersioning")
	} else if !denied(err) {
		return fmt.Errorf("versioning write check: %w", err)
	}
	switch {
	case hasLife:
		_, err = c.client.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{
			Bucket: bucket, LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: life.Rules}, TransitionDefaultMinimumObjectSize: life.TransitionDefaultMinimumObjectSize,
		})
	case lifeErr != nil && apiCode(lifeErr) == "NoSuchLifecycleConfiguration":
		err = c.probeLifecycle(ctx, &writable)
	default:
		err = errSkipped
	}
	if err == nil {
		writable = append(writable, "s3:PutLifecycleConfiguration")
	} else if !errors.Is(err, errSkipped) && !denied(err) {
		return fmt.Errorf("lifecycle write check: %w", err)
	}
	pol, err := c.client.GetBucketPolicy(ctx, &s3.GetBucketPolicyInput{Bucket: bucket})
	switch {
	case err == nil:
		_, err = c.client.PutBucketPolicy(ctx, &s3.PutBucketPolicyInput{Bucket: bucket, Policy: pol.Policy})
	case apiCode(err) == "NoSuchBucketPolicy":
		_, err = c.client.DeleteBucketPolicy(ctx, &s3.DeleteBucketPolicyInput{Bucket: bucket})
	case refusedRead(err), apiCode(err) == "NotImplemented":
		err = errSkipped
	default:
		return fmt.Errorf("read policy: %w", err)
	}
	if err == nil {
		writable = append(writable, "s3:PutBucketPolicy")
	} else if !errors.Is(err, errSkipped) && !denied(err) {
		return fmt.Errorf("policy write check: %w", err)
	}
	if len(writable) > 0 {
		c.out.add(ProblemSettingsWrite, strings.Join(writable, ", "), true)
	}
	return c.hidden(ctx)
}

var errSkipped = errors.New("skipped")

func (c s3Protect) probeLifecycle(ctx context.Context, writable *[]string) error {
	bucket := aws.String(c.bucket)
	_, err := c.client.PutBucketLifecycleConfiguration(ctx, &s3.PutBucketLifecycleConfigurationInput{
		Bucket: bucket,
		LifecycleConfiguration: &types.BucketLifecycleConfiguration{Rules: []types.LifecycleRule{{
			ID:                             aws.String("ingrest-protection-check"),
			Status:                         types.ExpirationStatusEnabled,
			Filter:                         &types.LifecycleRuleFilter{Prefix: aws.String(c.prefix + protectDir)},
			AbortIncompleteMultipartUpload: &types.AbortIncompleteMultipartUpload{DaysAfterInitiation: aws.Int32(1)},
		}}},
	})
	if err != nil {
		return err
	}
	if _, err := c.client.DeleteBucketLifecycle(ctx, &s3.DeleteBucketLifecycleInput{Bucket: bucket}); err != nil {
		*writable = append(*writable, "s3:PutLifecycleConfiguration")
		return errSkipped
	}
	return nil
}

func rulePrefix(r types.LifecycleRule) (string, bool) {
	f := r.Filter
	switch {
	case f == nil:
		return aws.ToString(r.Prefix), true //nolint:staticcheck
	case f.And != nil:
		return aws.ToString(f.And.Prefix), len(f.And.Tags) == 0 && f.And.ObjectSizeGreaterThan == nil && f.And.ObjectSizeLessThan == nil
	case f.Tag != nil || f.ObjectSizeGreaterThan != nil || f.ObjectSizeLessThan != nil:
		return "", false
	}
	return aws.ToString(f.Prefix), true
}

func (c s3Protect) lifecycle(rules []types.LifecycleRule) {
	days, limited, abort := 0, false, false
	for _, r := range rules {
		if r.Status != types.ExpirationStatusEnabled {
			continue
		}
		p, whole := rulePrefix(r)
		covers := strings.HasPrefix(c.prefix, p)
		if !covers && !strings.HasPrefix(p, c.prefix) {
			continue
		}
		if e := r.Expiration; e != nil && (aws.ToInt32(e.Days) > 0 || e.Date != nil) {
			c.out.add(ProblemExpiresCurrent, aws.ToString(r.ID), true)
		}
		if n := r.NoncurrentVersionExpiration; n != nil && aws.ToInt32(n.NoncurrentDays) > 0 {
			if d := int(aws.ToInt32(n.NoncurrentDays)); days == 0 || d < days {
				days = d
			}
			limited = limited || covers && whole
		}
		if r.AbortIncompleteMultipartUpload != nil && covers && whole {
			abort = true
		}
	}
	if limited {
		c.out.HistoryDays = days
	} else {
		c.out.add(ProblemNoHistoryLimit, "", false)
	}
	if !abort {
		c.out.add(ProblemNoMultipartStop, "", false)
	}
}

func (c s3Protect) versionDelete(ctx context.Context) error {
	key := c.prefix + protectDir + uuid.Must(uuid.NewV7()).String()
	put, err := c.client.PutObject(ctx, &s3.PutObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(key), Body: strings.NewReader("ingrest protection check\n")})
	if err != nil {
		return fmt.Errorf("write a test object: %w", err)
	}
	if aws.ToString(put.VersionId) == "" {
		c.out.add(ProblemVersioningOff, "the bucket returned no version id", true)
		return nil
	}
	_, err = c.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(key), VersionId: put.VersionId})
	switch {
	case err == nil:
		c.out.add(ProblemVersionDelete, "s3:DeleteObjectVersion", true)
		return nil
	case !denied(err):
		_, _ = c.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(key)})
		return fmt.Errorf("version delete check: %w", err)
	}
	_, _ = c.client.DeleteObject(ctx, &s3.DeleteObjectInput{Bucket: aws.String(c.bucket), Key: aws.String(key)})
	return nil
}

func (c s3Protect) hidden(ctx context.Context) error {
	p := s3.NewListObjectVersionsPaginator(c.client, &s3.ListObjectVersionsInput{Bucket: aws.String(c.bucket), Prefix: aws.String(c.prefix)})
	for page := 0; p.HasMorePages(); page++ {
		if page == hiddenPagesMax {
			c.out.HiddenPartial = true
			return nil
		}
		out, err := p.NextPage(ctx)
		if refusedRead(err) {
			c.out.add(ProblemNoPermission, "s3:ListBucketVersions", false)
			return nil
		}
		if err != nil {
			return fmt.Errorf("list versions: %w", err)
		}
		for _, v := range out.Versions {
			if !aws.ToBool(v.IsLatest) {
				c.out.HiddenBytes += aws.ToInt64(v.Size)
			}
		}
	}
	return nil
}

func (s *Service) checkProtection(ctx context.Context, v storageView) *BackupStorageProtection {
	if !v.cfg.Protected || v.kind != KindS3 {
		return nil
	}
	st, err := newS3Store(v.cfg, v.secret)
	if err != nil {
		out := BackupStorageProtection{Problems: []BackupProtectionProblem{}, Error: err.Error(), CheckedAt: s.now().UTC()}
		out.settle()
		return &out
	}
	out := checkS3Protection(ctx, st, s.now().UTC())
	return &out
}

func (s *Service) refreshProtection(ctx context.Context, v storageView, force bool) {
	if !v.cfg.Protected {
		return
	}
	if !force {
		r, err := s.storageRow(ctx, v.id)
		if err != nil {
			return
		}
		if p := parseStatus(r).Protection; p != nil && s.now().Sub(p.CheckedAt) < protectEvery {
			return
		}
	}
	p := s.checkProtection(ctx, v)
	_ = s.updateStatusIf(ctx, v.id, func(r db.BackupStorage) bool { return s.stillStored(r, v) }, func(st *storageStatus) { st.Protection = p })
}

func (s *Service) stillStored(r db.BackupStorage, v storageView) bool {
	cur, err := s.open(r)
	if err != nil {
		return false
	}
	a, aerr := json.Marshal([]any{cur.kind, cur.cfg, cur.secret})
	b, berr := json.Marshal([]any{v.kind, v.cfg, v.secret})
	return aerr == nil && berr == nil && bytes.Equal(a, b)
}
