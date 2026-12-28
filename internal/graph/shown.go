package graph

import (
	"context"

	"github.com/zaentrum/katalog-manager/internal/config"
	"github.com/zaentrum/katalog-manager/internal/filenames"
)

// What the API says of a file beside the path the catalog keeps (K.C39): the
// storage it lies on and its path within it, and in a sentence, where one text
// has to do for both, the two as a library's folder is written.

// onStorage is the storage of the file at path and its path there; no storage,
// and path as it is, for one that lies on none.
func onStorage(cfg config.Config, path string) (*string, string) {
	volume, within, ok := cfg.OnVolume(path)
	if !ok {
		return nil, path
	}
	return &volume, within
}

// onStorageOf is onStorage of a path there may be none of.
func onStorageOf(cfg config.Config, path *string) (*string, *string) {
	if path == nil || *path == "" {
		return nil, nil
	}
	on, within := onStorage(cfg, *path)
	return on, &within
}

// withinStorage is the field that says the path on its storage of the file at
// path, of which there may be none.
func withinStorage(ctx context.Context, cfg config.Config, field string, path *string) (*string, error) {
	_, within := onStorageOf(cfg, path)
	if within == nil {
		return nil, nil
	}
	said, err := filenames.Within(ctx, field, *path, *within)
	if err != nil {
		return nil, err
	}
	return &said, nil
}

// inOneText is the file at path in one text, media:/movies/…, and path as it is
// for one that lies on no storage.
func inOneText(cfg config.Config, path string) string {
	volume, within, ok := cfg.OnVolume(path)
	if !ok {
		return path
	}
	return folderName(&volume, "/"+within)
}

// Said is how an error's message leaves the service towards a person: the
// paths in it written so.
func Said(cfg config.Config) func(string) string {
	return func(text string) string { return sentence(cfg, text) }
}

// sentence is a sentence with the paths in it written so.
func sentence(cfg config.Config, text string) string {
	return cfg.InText(text, func(volume, within string) string { return folderName(&volume, "/"+within) })
}

func sentences(cfg config.Config, texts []string) []string {
	out := make([]string, 0, len(texts))
	for _, t := range texts {
		out = append(out, sentence(cfg, t))
	}
	return out
}

func sentenceOf(cfg config.Config, text *string) *string {
	if text == nil {
		return nil
	}
	said := sentence(cfg, *text)
	return &said
}
