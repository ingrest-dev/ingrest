package stacks

import (
	"context"
	"errors"
	"fmt"
	"io"
	"maps"
	"os"
	"path/filepath"
	"slices"
	"strings"

	"github.com/compose-spec/compose-go/v2/types"

	"github.com/ingrest-dev/ingrest/internal/compose"
	"github.com/ingrest-dev/ingrest/internal/store/db"
)

type StackVolumeOwner struct {
	Path string `json:"path" doc:"Bind volume path relative to the stack directory"`
	UID  int    `json:"uid" doc:"Numeric user of the service inside the container"`
	GID  int    `json:"gid"`
}

func volumePath(v types.ServiceVolumeConfig, dir string, files []string) (string, bool) {
	if v.Type != types.VolumeTypeBind || v.ReadOnly {
		return "", false
	}
	rel, err := filepath.Rel(dir, v.Source)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, "../") || slices.Contains(files, rel) {
		return "", false
	}
	return rel, true
}

func volumeOwners(p *types.Project, dir string, files []string) ([]StackVolumeOwner, []string) {
	services := maps.Clone(p.Services)
	maps.Copy(services, p.DisabledServices)
	found := map[string]StackVolumeOwner{}
	mixed := map[string]bool{}
	var stack []string
	for _, name := range slices.Sorted(maps.Keys(services)) {
		s := services[name]
		uid, gid, ok := compose.NumericUser(s.User)
		if !ok {
			continue
		}
		for _, v := range s.Volumes {
			if v.Type == types.VolumeTypeBind && filepath.Clean(v.Source) == filepath.Clean(dir) {
				stack = append(stack, name)
			}
			rel, ok := volumePath(v, dir, files)
			if !ok {
				continue
			}
			o := StackVolumeOwner{Path: rel, UID: uid, GID: gid}
			if prev, seen := found[rel]; seen && prev != o {
				mixed[rel] = true
			}
			found[rel] = o
		}
	}
	owners, warnings := []StackVolumeOwner{}, []string{}
	for _, name := range stack {
		warnings = append(warnings, name+": mounts the stack directory, which stays owned by root: a container that owns it could replace compose.yml")
	}
	for _, rel := range slices.Sorted(maps.Keys(found)) {
		if mixed[rel] {
			warnings = append(warnings, rel+": services run as different users, the owner stays as it is")
			continue
		}
		owners = append(owners, found[rel])
	}
	return owners, warnings
}

func (s *Service) ownsVolumes(row db.Stack) bool {
	return row.Source != "import" && filepath.Dir(row.Dir) == filepath.Clean(s.deps.Root)
}

func (s *Service) prepareVolumes(ctx context.Context, out io.Writer, row db.Stack) {
	if s.chown == nil || !s.ownsVolumes(row) {
		return
	}
	st := setupOf(row)
	files, err := s.readBundle(row)
	if err != nil {
		fmt.Fprintf(out, "volume owners skipped: %v\n", err)
		return
	}
	p, err := loadBundle(ctx, projectOf(row), row.Dir, st, files)
	if err != nil {
		fmt.Fprintf(out, "volume owners skipped: %v\n", err)
		return
	}
	owners, _ := volumeOwners(p, row.Dir, st.paths())
	if len(owners) == 0 {
		return
	}
	root, err := os.OpenRoot(row.Dir)
	if err != nil {
		fmt.Fprintf(out, "volume owners skipped: %v\n", err)
		return
	}
	defer func() { _ = root.Close() }()
	for _, o := range owners {
		uid, gid, err := compose.HostOwner(row.Runtime, o.UID, o.GID)
		if err == nil {
			var changed bool
			if changed, err = compose.ApplyOwner(root, o.Path, uid, gid, s.chown); changed && err == nil {
				fmt.Fprintf(out, "volume %s: owner set for container user %d:%d\n", o.Path, o.UID, o.GID)
			}
		}
		if err != nil {
			fmt.Fprintf(out, "volume %s: owner not set: %v\n", o.Path, err)
		}
	}
}

func (s *Service) chownTree(row db.Stack, paths []string) error {
	if s.chown == nil {
		return nil
	}
	cred, err := compose.Cred(row.Runtime)
	if err != nil || cred == nil {
		return err
	}
	uid, gid := int(cred.Uid), int(cred.Gid)
	root, err := os.OpenRoot(row.Dir)
	if err != nil {
		return err
	}
	defer func() { _ = root.Close() }()
	for _, p := range append(append([]string{"."}, setupOf(row).paths()...), paths...) {
		if err := s.chown(root, p, uid, gid); err != nil && !errors.Is(err, os.ErrNotExist) {
			return err
		}
	}
	return nil
}
