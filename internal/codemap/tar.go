package codemap

import (
	"archive/tar"
	"compress/gzip"
	"context"
	"errors"
	"io"
	"io/fs"
	"iter"
	"slices"
	"strings"
)

// Tar reads the files of a gzip tarball whose paths sit under one top
// directory, as a forge's archive of a ref has them, and drops that
// directory. It skips what Dir skips, links, absolute paths and paths that
// leave the tree, and reads what Dir reads, until ctx ends. err is the
// read's error once the files are read.
func Tar(ctx context.Context, r io.Reader) (files iter.Seq2[string, []byte], err func() error) {
	var readErr error
	files = func(yield func(string, []byte) bool) {
		gz, err := gzip.NewReader(r)
		if err != nil {
			readErr = err
			return
		}
		tr := tar.NewReader(ctxReader{ctx, gz})
		var o others
		for {
			hd, err := tr.Next()
			if err == io.EOF || ctx.Err() != nil {
				return
			}
			if err != nil && !errors.Is(err, tar.ErrInsecurePath) {
				readErr = err
				return
			}
			top, p, _ := strings.Cut(hd.Name, "/")
			if hd.Typeflag != tar.TypeReg || hd.Size > 1<<20 || top == "" || top == ".." || badPath(p) || !fs.ValidPath(p) || skipped(p) {
				continue
			}
			var src []byte
			if o.read(p, hd.Size) {
				src = make([]byte, hd.Size)
				if _, err := io.ReadFull(tr, src); err != nil {
					if ctx.Err() == nil {
						readErr = err
					}
					return
				}
			}
			if !yield(p, src) {
				return
			}
		}
	}
	return files, func() error { return readErr }
}

// ctxReader reads r until ctx ends, so that skipping a large entry stops
// there too.
type ctxReader struct {
	ctx context.Context
	r   io.Reader
}

func (c ctxReader) Read(b []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	return c.r.Read(b)
}

func skipped(p string) bool {
	dirs := strings.Split(p, "/")
	return slices.ContainsFunc(dirs[:len(dirs)-1], skipDir)
}
