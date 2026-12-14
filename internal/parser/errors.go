package parser

import (
	"errors"
	"fmt"
)

// Sentinel errors. Use errors.Is to test for these categories.
var (
	ErrUnsupported      = errors.New("parser does not support this file type")
	ErrUnavailable      = errors.New("parser is unavailable")
	ErrUnknownParser    = errors.New("unknown parser")
	ErrUnknownExtension = errors.New("file has no recognized extension")
	ErrNotImplemented   = errors.New("extraction not implemented")
	ErrTooLarge         = errors.New("file exceeds configured size limit")
	ErrBlockLimit       = errors.New("block limit exceeded")
	ErrNoText           = errors.New("no extractable text")
)

// UnsupportedError reports that a parser cannot handle a file extension.
type UnsupportedError struct {
	Parser string
	Ext    string
	Path   string
}

func (e *UnsupportedError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("%s: parser %q does not support extension %q", e.Path, e.Parser, e.Ext)
	}
	return fmt.Sprintf("parser %q does not support extension %q", e.Parser, e.Ext)
}

func (e *UnsupportedError) Unwrap() error { return ErrUnsupported }

// UnavailableError reports that a parser is known but not currently usable.
type UnavailableError struct {
	Parser string
	Path   string
	Reason string
}

func (e *UnavailableError) Error() string {
	msg := fmt.Sprintf("parser %q is unavailable", e.Parser)
	if e.Reason != "" {
		msg += ": " + e.Reason
	}
	if e.Path != "" {
		msg = e.Path + ": " + msg
	}
	return msg
}

func (e *UnavailableError) Unwrap() error { return ErrUnavailable }

// UnknownParserError reports that a parser name is not registered.
type UnknownParserError struct {
	Parser string
	Path   string
}

func (e *UnknownParserError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("%s: unknown parser %q", e.Path, e.Parser)
	}
	return fmt.Sprintf("unknown parser %q", e.Parser)
}

func (e *UnknownParserError) Unwrap() error { return ErrUnknownParser }

// UnknownExtensionError reports that a path has no recognizable extension.
type UnknownExtensionError struct {
	Path string
}

func (e *UnknownExtensionError) Error() string {
	return fmt.Sprintf("%s: file has no recognized extension", e.Path)
}

func (e *UnknownExtensionError) Unwrap() error { return ErrUnknownExtension }

// NotImplementedError reports a format the engine is expected to handle but
// whose extraction is not implemented yet.
type NotImplementedError struct {
	Parser string
	Ext    string
	Path   string
}

func (e *NotImplementedError) Error() string {
	if e.Path != "" {
		return fmt.Sprintf("%s: %s extraction for %q not implemented", e.Path, e.Parser, e.Ext)
	}
	return fmt.Sprintf("%s extraction for %q not implemented", e.Parser, e.Ext)
}

func (e *NotImplementedError) Unwrap() error { return ErrNotImplemented }

// TooLargeError reports that a file exceeds a configured size limit.
type TooLargeError struct {
	Path  string
	Size  int64
	Limit int64
}

func (e *TooLargeError) Error() string {
	return fmt.Sprintf("%s: size %d exceeds limit %d bytes", e.Path, e.Size, e.Limit)
}

func (e *TooLargeError) Unwrap() error { return ErrTooLarge }

// NoTextError reports a file that parsed but yielded no readable text
// (for example a scanned PDF without a text layer).
type NoTextError struct {
	Path   string
	Format string
}

func (e *NoTextError) Error() string {
	msg := "no extractable text"
	if e.Format != "" {
		msg += " in " + e.Format
	}
	if e.Path != "" {
		msg = e.Path + ": " + msg
	}
	return msg
}

func (e *NoTextError) Unwrap() error { return ErrNoText }
