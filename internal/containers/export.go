package containers

import (
	"context"
	"io"

	"github.com/moby/moby/client"
)

func (s *Service) ExportFS(ctx context.Context, id string, w io.Writer) error {
	h, ins, err := s.find(ctx, id)
	if err != nil {
		return err
	}
	if ins.State == nil || !ins.State.Running {
		return &RuntimeError{Err: ErrNotRunning}
	}
	res, err := h.cli.ContainerExport(ctx, ins.ID, client.ContainerExportOptions{})
	if err != nil {
		return runtimeErr(err)
	}
	defer func() { _ = res.Close() }()
	_, err = io.Copy(w, res)
	return err
}

func (s *Service) SaveImage(ctx context.Context, runtime, image string, w io.Writer) error {
	h, err := s.handle(ctx, runtime)
	if err != nil {
		return err
	}
	ins, err := h.cli.ImageInspect(ctx, image)
	if err != nil {
		return runtimeErr(err)
	}
	res, err := h.cli.ImageSave(ctx, []string{ins.ID})
	if err != nil {
		return runtimeErr(err)
	}
	defer func() { _ = res.Close() }()
	_, err = io.Copy(w, res)
	return err
}
