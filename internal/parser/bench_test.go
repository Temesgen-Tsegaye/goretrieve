package parser_test

import (
	"bufio"
	"context"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"testing"

	"goretrieve/internal/document"
	"goretrieve/internal/parser"
	"goretrieve/internal/parser/advanced"
	"goretrieve/internal/parser/basic"
)

var benchSizes = []struct {
	name  string
	bytes int64
}{
	{"1MB", 1 << 20},
	{"50MB", 50 << 20},
	{"500MB", 500 << 20},
}

// BenchmarkBasicText streams plain text at three sizes. Throughput is MB/s
// (b.SetBytes), allocations are B/op and allocs/op, and peak_rss_mb is the
// process high-water mark from /proc/self/status.
func BenchmarkBasicText(b *testing.B) {
	chunk := textBenchChunk()
	for _, sz := range benchSizes {
		b.Run(sz.name, func(b *testing.B) {
			path, size := writeBenchFixture(b, "text-"+sz.name+".txt", sz.bytes, chunk)
			p := basic.New(parser.LimitsConfig{})
			runParseBench(b, p, path, size)
		})
	}
}

// BenchmarkAdvancedMarkdown exercises headings, paragraphs, nested lists,
// fenced code and tables at three sizes.
func BenchmarkAdvancedMarkdown(b *testing.B) {
	chunk := markdownBenchChunk()
	for _, sz := range benchSizes {
		b.Run(sz.name, func(b *testing.B) {
			path, size := writeBenchFixture(b, "guide-"+sz.name+".md", sz.bytes, chunk)
			p := advanced.New(parser.LimitsConfig{})
			runParseBench(b, p, path, size)
		})
	}
}

type benchSink struct {
	blocks int
	chars  int64
}

func (s *benchSink) WriteBlock(_ context.Context, blk document.ContentBlock) error {
	s.blocks++
	s.chars += int64(len(blk.Content))
	return nil
}

func runParseBench(b *testing.B, p parser.Parser, path string, size int64) {
	b.Helper()
	req := parser.ParseRequest{FilePath: path, DocID: "bench"}
	ctx := context.Background()
	sink := &benchSink{}

	hwmBefore := peakRSSKB()
	var blocks int
	b.SetBytes(size)
	b.ReportAllocs()
	b.ResetTimer()
	for i := 0; i < b.N; i++ {
		sink.blocks, sink.chars = 0, 0
		if _, err := p.Parse(ctx, req, sink); err != nil {
			b.Fatalf("parse: %v", err)
		}
		blocks += sink.blocks
	}
	b.StopTimer()

	if hwmAfter := peakRSSKB(); hwmAfter > 0 {
		b.ReportMetric(float64(hwmAfter)/1024, "peak_rss_mb")
		if hwmBefore > 0 && hwmAfter > hwmBefore {
			b.ReportMetric(float64(hwmAfter-hwmBefore)/1024, "rss_growth_mb")
		}
	}
	if b.N > 0 {
		b.ReportMetric(float64(blocks)/float64(b.N), "blocks/op")
	}
}

// writeBenchFixture streams chunk to a file until at least size bytes exist.
// It never holds the fixture in memory.
func writeBenchFixture(b *testing.B, name string, size int64, chunk string) (string, int64) {
	b.Helper()
	path := filepath.Join(b.TempDir(), name)
	f, err := os.Create(path)
	if err != nil {
		b.Fatal(err)
	}
	w := bufio.NewWriterSize(f, 1<<20)
	var written int64
	for written < size {
		n, err := w.WriteString(chunk)
		if err != nil {
			f.Close()
			b.Fatal(err)
		}
		written += int64(n)
	}
	if err := w.Flush(); err != nil {
		f.Close()
		b.Fatal(err)
	}
	if err := f.Close(); err != nil {
		b.Fatal(err)
	}
	return path, written
}

func textBenchChunk() string {
	var b strings.Builder
	for b.Len() < 4096 {
		b.WriteString("The quick brown fox jumps over the lazy dog while the benchmark streams this paragraph.\n")
		b.WriteString("It continues for a second line so paragraph assembly and whitespace handling are exercised.\n\n")
	}
	return b.String()
}

func markdownBenchChunk() string {
	var b strings.Builder
	for b.Len() < 4096 {
		b.WriteString("## Benchmark section\n\n")
		b.WriteString("A paragraph of prose that the structured parser turns into a paragraph block.\n\n")
		b.WriteString("- first item\n- second item\n  - nested item\n\n")
		b.WriteString("```go\nx := 1\ny := x + 1\n```\n\n")
		b.WriteString("| Name | Value |\n| --- | --- |\n| alpha | 1 |\n| beta | 2 |\n\n")
	}
	return b.String()
}

// peakRSSKB reads VmHWM (peak resident set size) on Linux. It returns 0 when
// the file is unavailable, in which case RSS metrics are omitted.
func peakRSSKB() int64 {
	data, err := os.ReadFile("/proc/self/status")
	if err != nil {
		return 0
	}
	for _, line := range strings.Split(string(data), "\n") {
		if !strings.HasPrefix(line, "VmHWM:") {
			continue
		}
		fields := strings.Fields(line)
		if len(fields) < 2 {
			return 0
		}
		kb, err := strconv.ParseInt(fields[1], 10, 64)
		if err != nil {
			return 0
		}
		return kb
	}
	return 0
}
