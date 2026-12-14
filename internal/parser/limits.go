package parser

import (
	"context"
	"fmt"

	"goretrieve/internal/document"
)

// LimitingSink wraps a BlockSink and enforces a maximum number of blocks.
type LimitingSink struct {
	Inner     BlockSink
	MaxBlocks int
	count     int
}

// WriteBlock implements BlockSink.
func (s *LimitingSink) WriteBlock(ctx context.Context, b document.ContentBlock) error {
	if s.MaxBlocks > 0 && s.count >= s.MaxBlocks {
		return fmt.Errorf("%w: maximum of %d blocks reached", ErrBlockLimit, s.MaxBlocks)
	}
	s.count++
	return s.Inner.WriteBlock(ctx, b)
}
