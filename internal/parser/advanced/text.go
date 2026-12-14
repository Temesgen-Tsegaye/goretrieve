package advanced

import (
	"context"
	"fmt"
	"io"
	"os"
	"strings"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

// markdownArtifactLimit bounds when the raw markdown twin is written. Larger
// files stay streaming and skip the full-document artifact.
const markdownArtifactLimit = 4 << 20

func (a *Advanced) newStructuredEmitter(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink) (*emitter, parser.ArtifactSink) {
	artifacts, _ := sink.(parser.ArtifactSink)
	if a.limits.MaxBlocks > 0 {
		sink = &parser.LimitingSink{Inner: sink, MaxBlocks: a.limits.MaxBlocks}
	}
	e := newEmitter(ctx, req, sink, a.maxBlockBytes())
	e.artifacts = artifacts
	return e, artifacts
}

func (a *Advanced) openLimited(path string) (*os.File, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, err
	}
	st, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, err
	}
	if a.limits.MaxFileBytes > 0 && st.Size() > a.limits.MaxFileBytes {
		f.Close()
		return nil, &parser.TooLargeError{Path: path, Size: st.Size(), Limit: a.limits.MaxFileBytes}
	}
	return f, nil
}

func (a *Advanced) parseHTML(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, ext string) (*document.Metadata, error) {
	f, err := a.openLimited(req.FilePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	e, _ := a.newStructuredEmitter(ctx, req, sink)
	e.element = ext
	if err := a.emitHTML(ctx, e, f); err != nil {
		return nil, err
	}
	return e.finish()
}

func (a *Advanced) parseCSV(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, ext string) (*document.Metadata, error) {
	f, err := a.openLimited(req.FilePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	e, _ := a.newStructuredEmitter(ctx, req, sink)
	e.element = ext
	if err := a.emitCSV(ctx, e, f, ext); err != nil {
		return nil, err
	}
	return e.finish()
}

func (a *Advanced) parseMarkdown(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, ext string) (*document.Metadata, error) {
	f, err := a.openLimited(req.FilePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	e, artifacts := a.newStructuredEmitter(ctx, req, sink)
	e.element = ext

	st, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if artifacts != nil && st.Size() <= markdownArtifactLimit {
		data, err := io.ReadAll(f)
		if err != nil {
			return nil, err
		}
		if err := artifacts.WriteArtifact(ctx, "document.md", data); err != nil {
			return nil, err
		}
		if _, err := f.Seek(0, io.SeekStart); err != nil {
			return nil, err
		}
	}
	if err := a.emitMarkdown(ctx, e, f); err != nil {
		return nil, err
	}
	return e.finish()
}

// emitMarkdownImage writes a standalone markdown image, decoding data URIs
// into sidecar assets when an ArtifactSink is available.
func (e *emitter) emitMarkdownImage(alt, dest string) error {
	src := strings.TrimSpace(dest)
	meta := map[string]any{}
	if strings.HasPrefix(src, "data:") {
		if e.artifacts != nil {
			if mime, data, ok := decodeDataURI(src); ok {
				name := fmt.Sprintf("assets/image-%04d.%s", e.seq, imageExt(mime))
				if err := e.artifacts.WriteArtifact(e.ctx, name, data); err != nil {
					return err
				}
				src = name
				meta["mimetype"] = mime
			} else {
				src = ""
			}
		} else {
			meta["embedded_image"] = true
			src = ""
		}
	}
	if src != "" {
		meta["src"] = src
	}
	alt = strings.TrimSpace(alt)
	if alt == "" && src == "" {
		return nil
	}
	if len(meta) == 0 {
		meta = nil
	}
	return e.write(document.ContentBlock{Type: document.TypeImage, Content: alt, Meta: meta})
}

// markdownImage matches a line that consists solely of a markdown image.
func markdownImage(line string) (alt, dest string, ok bool) {
	s := strings.TrimSpace(line)
	if !strings.HasPrefix(s, "![") {
		return "", "", false
	}
	closeAlt := strings.Index(s, "](")
	if closeAlt < 0 || !strings.HasSuffix(s, ")") {
		return "", "", false
	}
	alt = s[2:closeAlt]
	dest = s[closeAlt+2 : len(s)-1]
	if i := strings.IndexAny(dest, " \t"); i >= 0 {
		dest = dest[:i]
	}
	return alt, dest, true
}
