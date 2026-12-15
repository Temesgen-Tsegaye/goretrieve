package advanced

import (
	"bufio"
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"fmt"
	"io"
	"mime"
	"mime/multipart"
	"mime/quotedprintable"
	"net/mail"
	"net/textproto"
	"strings"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
)

const maxMailPartBytes = 16 << 20

// isMailExt reports whether the extension is an email container.
func isMailExt(ext string) bool {
	return ext == "eml" || ext == "mbox"
}

func (a *Advanced) parseMail(ctx context.Context, req parser.ParseRequest, sink parser.BlockSink, ext string) (*document.Metadata, error) {
	f, err := a.openLimited(req.FilePath)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	e, _ := a.newStructuredEmitter(ctx, req, sink)
	e.element = ext
	if ext == "mbox" {
		err = a.emitMbox(ctx, e, f)
	} else {
		msg, rerr := mail.ReadMessage(bufio.NewReaderSize(f, 64*1024))
		if rerr != nil {
			return nil, fmt.Errorf("advanced: read email: %w", rerr)
		}
		err = a.emitMailMessage(ctx, e, msg, "eml")
	}
	if err != nil {
		return nil, err
	}
	if e.seq == 0 {
		return nil, &parser.NoTextError{Path: req.FilePath, Format: ext}
	}
	return e.finish()
}

func (a *Advanced) emitMbox(ctx context.Context, e *emitter, r io.Reader) error {
	br := bufio.NewReaderSize(r, 64*1024)
	var cur bytes.Buffer
	msgNo := 0
	flush := func() error {
		if cur.Len() == 0 {
			return nil
		}
		msgNo++
		e.element = fmt.Sprintf("mbox:message-%d", msgNo)
		msg, err := mail.ReadMessage(bytes.NewReader(cur.Bytes()))
		if err != nil {
			// Keep the raw message as text instead of aborting the archive.
			if perr := e.paragraph(strings.TrimSpace(cur.String())); perr != nil {
				return perr
			}
			cur.Reset()
			return nil
		}
		if err := a.emitMailMessage(ctx, e, msg, fmt.Sprintf("mbox:message-%d", msgNo)); err != nil {
			return err
		}
		cur.Reset()
		return nil
	}
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		line, rerr := br.ReadString('\n')
		if strings.HasPrefix(line, "From ") && cur.Len() > 0 {
			if err := flush(); err != nil {
				return err
			}
		}
		if cur.Len()+len(line) > maxMailPartBytes {
			return fmt.Errorf("mbox message exceeds %d bytes", maxMailPartBytes)
		}
		cur.WriteString(line)
		if rerr != nil {
			if errors.Is(rerr, io.EOF) {
				break
			}
			return rerr
		}
	}
	if err := flush(); err != nil {
		return err
	}
	return nil
}

func (a *Advanced) emitMailMessage(ctx context.Context, e *emitter, msg *mail.Message, element string) error {
	e.element = element
	var headers []string
	for _, h := range []string{"Subject", "From", "To", "Date"} {
		if v := strings.TrimSpace(msg.Header.Get(h)); v != "" {
			headers = append(headers, h+": "+decodeHeader(v))
		}
	}
	if len(headers) > 0 {
		if err := e.paragraph(strings.Join(headers, "\n")); err != nil {
			return err
		}
	}
	return a.walkMailPart(ctx, e, textproto.MIMEHeader(msg.Header), msg.Body, 0)
}

func (a *Advanced) walkMailPart(ctx context.Context, e *emitter, header textproto.MIMEHeader, body io.Reader, depth int) error {
	if depth > 8 {
		return nil
	}
	ct := header.Get("Content-Type")
	if ct == "" {
		ct = "text/plain"
	}
	mediaType, params, err := mime.ParseMediaType(ct)
	if err != nil {
		mediaType = "text/plain"
	}
	if strings.HasPrefix(mediaType, "multipart/") {
		boundary := params["boundary"]
		if boundary == "" {
			return nil
		}
		mr := multipart.NewReader(body, boundary)
		for {
			part, perr := mr.NextPart()
			if errors.Is(perr, io.EOF) {
				break
			}
			if perr != nil {
				return perr
			}
			if werr := a.walkMailPart(ctx, e, part.Header, part, depth+1); werr != nil {
				part.Close()
				return werr
			}
			part.Close()
		}
		return nil
	}

	decoded, err := decodeTransferEncoding(header.Get("Content-Transfer-Encoding"), body)
	if err != nil {
		return err
	}
	data, err := io.ReadAll(io.LimitReader(decoded, maxMailPartBytes+1))
	if err != nil {
		return err
	}
	if len(data) > maxMailPartBytes {
		data = data[:maxMailPartBytes]
	}

	disposition, dparams, _ := mime.ParseMediaType(header.Get("Content-Disposition"))
	filename := dparams["filename"]
	if filename == "" {
		filename = params["name"]
	}
	isAttachment := filename != "" || strings.EqualFold(disposition, "attachment")

	prevElement := e.element
	if isAttachment {
		label := filename
		if label == "" {
			label = "attachment"
		}
		e.element = "attachment:" + label
	}
	defer func() { e.element = prevElement }()

	if mediaType == "text/html" {
		return a.emitHTML(ctx, e, bytes.NewReader(data))
	}
	if strings.EqualFold(filename, "penalty_calc.csv") || (mediaType == "text/csv") || strings.HasSuffix(strings.ToLower(filename), ".csv") {
		return a.emitCSV(ctx, e, bytes.NewReader(data), "csv")
	}
	if strings.HasPrefix(mediaType, "text/") || mediaType == "application/json" || mediaType == "application/xml" {
		return e.paragraph(strings.TrimSpace(string(data)))
	}
	// Unknown/binary attachment: keep a reference block instead of dropping it.
	if isAttachment {
		return e.write(document.ContentBlock{
			Type:    document.TypeImage,
			Content: filename,
			Meta:    map[string]any{"content_type": mediaType},
		})
	}
	return nil
}

func decodeTransferEncoding(encoding string, r io.Reader) (io.Reader, error) {
	switch strings.ToLower(strings.TrimSpace(encoding)) {
	case "quoted-printable":
		return quotedprintable.NewReader(r), nil
	case "base64":
		return base64.NewDecoder(base64.StdEncoding, r), nil
	default:
		return r, nil
	}
}

func decodeHeader(s string) string {
	if dec := new(mime.WordDecoder); dec != nil {
		if out, err := dec.DecodeHeader(s); err == nil {
			return out
		}
	}
	return s
}
