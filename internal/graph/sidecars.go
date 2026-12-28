package graph

import (
	"context"
	"strings"

	graphql "github.com/graph-gophers/graphql-go"

	"github.com/zaentrum/katalog-manager/internal/filenames"
	"github.com/zaentrum/katalog-manager/internal/model"
	"github.com/zaentrum/katalog-manager/internal/store"
)

// SidecarFiles is Item.sidecarFiles: none on a catalog without migration 071.
func (r *itemResolver) SidecarFiles(ctx context.Context) ([]*sidecarFileResolver, error) {
	ready, err := r.s.SidecarFilesReady(ctx, r.s.Pool())
	if err != nil || !ready {
		return []*sidecarFileResolver{}, err
	}
	files, err := r.s.SidecarFilesOf(ctx, r.s.Pool(), r.m.ID)
	if err != nil {
		return nil, err
	}
	out := make([]*sidecarFileResolver, 0, len(files))
	for _, f := range files {
		out = append(out, &sidecarFileResolver{f})
	}
	return out, nil
}

type sidecarFileResolver struct{ m store.SidecarFile }

func (r *sidecarFileResolver) Role() string         { return strings.ToUpper(r.m.Role) }
func (r *sidecarFileResolver) ReadAt() graphql.Time { return graphql.Time{Time: r.m.ReadAt.UTC()} }

func (r *sidecarFileResolver) Path(ctx context.Context) (string, error) {
	return filenames.Path(ctx, "SidecarFile.path", r.m.Path)
}

// Reason is the words of the scan's list for a file that can't be read.
func (r *sidecarFileResolver) Reason() *string {
	if r.m.Readable {
		return nil
	}
	return model.ScanSentence(model.ScanDetailsUnreadable, nil)
}
