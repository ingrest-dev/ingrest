package apps

import (
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"net/http"
	"strings"
)

const EventDeploy = "deploy"

var providerEventHeaders = []string{"X-GitHub-Event", "X-Gitea-Event", "X-Forgejo-Event", "X-Gogs-Event", "X-Gitlab-Event"}

const githubMaxCommits = 2048

type PushRef struct {
	Ref      string
	Commit   string
	Before   string
	Deleted  bool
	Message  string
	Files    []string
	Complete bool
}

type pushCommit struct {
	ID       string   `json:"id"`
	Message  string   `json:"message"`
	Added    []string `json:"added"`
	Modified []string `json:"modified"`
	Removed  []string `json:"removed"`
}

type pushEvent struct {
	Ref         string       `json:"ref"`
	Before      string       `json:"before"`
	After       string       `json:"after"`
	Deleted     bool         `json:"deleted"`
	CheckoutSHA string       `json:"checkout_sha"`
	HeadCommit  *pushCommit  `json:"head_commit"`
	Commits     []pushCommit `json:"commits"`
	TotalGitLab int          `json:"total_commits_count"`
	TotalGitea  int          `json:"total_commits"`
}

func (e pushEvent) message() string {
	if e.HeadCommit != nil && e.HeadCommit.Message != "" {
		return e.HeadCommit.Message
	}
	head := e.commit()
	for _, c := range e.Commits {
		if c.ID == head {
			return c.Message
		}
	}
	return ""
}

func (e pushEvent) files() ([]string, bool) {
	if len(e.Commits) == 0 {
		return nil, false
	}
	total := max(e.TotalGitLab, e.TotalGitea)
	complete := total > 0 && total <= len(e.Commits) || total == 0 && len(e.Commits) < githubMaxCommits
	var out []string
	for _, c := range e.Commits {
		if c.Added == nil && c.Modified == nil && c.Removed == nil {
			complete = false
		}
		out = append(out, c.Added...)
		out = append(out, c.Modified...)
		out = append(out, c.Removed...)
	}
	return out, complete
}

func (e pushEvent) commit() string {
	if e.CheckoutSHA != "" {
		return e.CheckoutSHA
	}
	if e.HeadCommit != nil && e.HeadCommit.ID != "" {
		return e.HeadCommit.ID
	}
	return e.After
}

type bitbucketRef struct {
	Type   string `json:"type"`
	Name   string `json:"name"`
	Target struct {
		Hash string `json:"hash"`
	} `json:"target"`
}

func (b *bitbucketRef) ref() string {
	if b.Type == "tag" {
		return "refs/tags/" + b.Name
	}
	return "refs/heads/" + b.Name
}

func ParsePush(body []byte) ([]PushRef, error) {
	var p struct {
		pushEvent
		Push *struct {
			Changes []struct {
				New     *bitbucketRef `json:"new"`
				Old     *bitbucketRef `json:"old"`
				Commits []struct {
					Message string `json:"message"`
				} `json:"commits"`
			} `json:"changes"`
		} `json:"push"`
	}
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("%w: %w", ErrInvalid, err)
	}
	if p.Push == nil {
		deleted := p.Deleted || p.After != "" && strings.Trim(p.After, "0") == ""
		files, complete := p.files()
		return []PushRef{{Ref: p.Ref, Commit: p.commit(), Before: p.Before, Deleted: deleted, Message: p.message(), Files: files, Complete: complete}}, nil
	}
	out := []PushRef{}
	for _, c := range p.Push.Changes {
		switch {
		case c.New != nil:
			ref := PushRef{Ref: c.New.ref(), Commit: c.New.Target.Hash}
			if len(c.Commits) > 0 {
				ref.Message = c.Commits[0].Message
			}
			out = append(out, ref)
		case c.Old != nil:
			out = append(out, PushRef{Ref: c.Old.ref(), Deleted: true})
		}
	}
	return out, nil
}

func VerifySignature(r *http.Request, body []byte, secret string) bool {
	if secret == "" {
		return false
	}
	mac := hmac.New(sha256.New, []byte(secret))
	mac.Write(body)
	want := hex.EncodeToString(mac.Sum(nil))
	if sig := r.Header.Get("X-Hub-Signature-256"); sig != "" {
		return hmac.Equal([]byte(strings.TrimPrefix(sig, "sha256=")), []byte(want))
	}
	if hex, ok := strings.CutPrefix(r.Header.Get("X-Hub-Signature"), "sha256="); ok {
		return hmac.Equal([]byte(hex), []byte(want))
	}
	for _, h := range []string{"X-Gitea-Signature", "X-Forgejo-Signature", "X-Gogs-Signature"} {
		if sig := r.Header.Get(h); sig != "" {
			return hmac.Equal([]byte(sig), []byte(want))
		}
	}
	if tok := r.Header.Get("X-Gitlab-Token"); tok != "" {
		return subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1
	}
	return false
}

func VerifyToken(r *http.Request, secret string) bool {
	if secret == "" {
		return false
	}
	tok := r.Header.Get("X-Ingrest-Token")
	if tok == "" {
		tok = r.URL.Query().Get("token")
	}
	return tok != "" && subtle.ConstantTimeCompare([]byte(tok), []byte(secret)) == 1
}

func HookEvent(r *http.Request) string {
	for _, h := range providerEventHeaders {
		if v := r.Header.Get(h); v != "" {
			return strings.ToLower(v)
		}
	}
	switch v := strings.ToLower(r.Header.Get("X-Event-Key")); v {
	case "":
		return "push"
	case "repo:push":
		return "push"
	case "diagnostics:ping":
		return "ping"
	default:
		return v
	}
}

func providerEvent(r *http.Request) bool {
	for _, h := range append(providerEventHeaders, "X-Event-Key") {
		if r.Header.Get(h) != "" {
			return true
		}
	}
	return false
}

func HookAuth(r *http.Request, body []byte, secret string) (string, bool) {
	if VerifySignature(r, body, secret) {
		return HookEvent(r), true
	}
	if !VerifyToken(r, secret) {
		return "", false
	}
	if providerEvent(r) {
		return HookEvent(r), true
	}
	if refs, err := ParsePush(body); len(body) > 0 && err == nil && len(refs) > 0 && refs[0].Ref != "" {
		return "push", true
	}
	return EventDeploy, true
}
