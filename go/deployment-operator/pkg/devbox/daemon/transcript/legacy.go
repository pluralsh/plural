package transcript

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"strings"

	"github.com/klauspost/compress/zstd"
	"google.golang.org/protobuf/encoding/protojson"

	devboxv1 "github.com/pluralsh/plural/go/deployment-operator/pkg/devbox/api/v1"
)

// legacySuffix marks the files of the store this one replaced: zstd-compressed protojson lines of AcpEntity
// revisions, as segments (sessions/<session>/segments/) and compacted snapshot chunks (sessions/<session>/snapshot/).
const legacySuffix = ".ndjson.zst"

// importLegacy copies every revision in the old store's files into the database, then deletes them. Records are
// idempotent, so an import cut short by a crash is simply run again; unreadable files (a torn write) are skipped.
func (s *Store) importLegacy(ctx context.Context, dir string) error {
	if _, err := os.Stat(dir); errors.Is(err, os.ErrNotExist) {
		return nil
	}
	decoder, err := zstd.NewReader(nil)
	if err != nil {
		return err
	}
	defer decoder.Close()
	err = filepath.WalkDir(dir, func(path string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || !strings.HasSuffix(path, legacySuffix) {
			return err
		}
		entities, err := readLegacy(decoder, path)
		if err != nil {
			return nil
		}
		return s.Append(ctx, entities)
	})
	if err != nil {
		return err
	}
	return os.RemoveAll(dir)
}

func readLegacy(decoder *zstd.Decoder, path string) ([]*devboxv1.AcpEntity, error) {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	raw, err := decoder.DecodeAll(data, nil)
	if err != nil {
		return nil, err
	}
	var out []*devboxv1.AcpEntity
	for line := range bytes.SplitSeq(raw, []byte{'\n'}) {
		if len(bytes.TrimSpace(line)) == 0 {
			continue
		}
		e := &devboxv1.AcpEntity{}
		if err := (protojson.UnmarshalOptions{DiscardUnknown: true}).Unmarshal(line, e); err != nil {
			return nil, err
		}
		if e.GetKey().GetSessionId() != "" {
			out = append(out, e)
		}
	}
	return out, nil
}
