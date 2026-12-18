package backups

import "context"

func (s *Service) markCurrentExported(ctx context.Context, kind string) error {
	inputs, err := s.exportInputs(ctx, kind)
	if err != nil {
		return err
	}
	return s.markExport(ctx, &exportIssue{kind: kind, at: s.now().UTC(), complete: true, inputs: inputs})
}

func (s *Service) MarkKeysExported(ctx context.Context) error {
	return s.markCurrentExported(ctx, exportKeys)
}

func (s *Service) MarkStorageAccessExported(ctx context.Context) error {
	return s.markCurrentExported(ctx, exportAccess)
}
