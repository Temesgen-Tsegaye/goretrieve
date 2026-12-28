package postgres

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"goretrieve/internal/chunking"
)

func testPool(t *testing.T) (*pgxpool.Pool, string, context.Context) {
	t.Helper()
	dsn := strings.TrimSpace(os.Getenv("GORETRIEVE_TEST_POSTGRES_DSN"))
	if dsn == "" {
		t.Skip("GORETRIEVE_TEST_POSTGRES_DSN not set")
	}
	ctx := context.Background()
	pool, err := pgxpool.New(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	if err := pool.Ping(ctx); err != nil {
		pool.Close()
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return pool, fmt.Sprintf("%d", time.Now().UnixNano()), ctx
}

func TestPostgresKV(t *testing.T) {
	pool, suffix, ctx := testPool(t)
	table := "goretrieve_test_kv_" + suffix
	kv, err := NewKV(ctx, pool, table)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+kv.table) })

	_ = kv
	if err := kv.Upsert(ctx, "ns", map[string][]byte{"a": []byte("1"), "b": []byte("2")}); err != nil {
		t.Fatal(err)
	}
	v, ok, err := kv.Get(ctx, "ns", "a")
	if err != nil || !ok || string(v) != "1" {
		t.Fatalf("Get = %q ok=%v err=%v", v, ok, err)
	}
	_, ok, err = kv.Get(ctx, "ns", "missing")
	if err != nil || ok {
		t.Fatalf("missing key: ok=%v err=%v", ok, err)
	}
	many, err := kv.GetMany(ctx, "ns", []string{"a", "b", "c"})
	if err != nil || len(many) != 2 {
		t.Fatalf("GetMany = %v err=%v", many, err)
	}
	list, err := kv.List(ctx, "ns", "a")
	if err != nil || len(list) != 1 {
		t.Fatalf("List = %v err=%v", list, err)
	}
	if err := kv.Delete(ctx, "ns", []string{"a"}); err != nil {
		t.Fatal(err)
	}
	_, ok, _ = kv.Get(ctx, "ns", "a")
	if ok {
		t.Fatal("key not deleted")
	}
	if err := kv.Drop(ctx, "ns"); err != nil {
		t.Fatal(err)
	}
	all, _ := kv.List(ctx, "ns", "")
	if len(all) != 0 {
		t.Fatalf("namespace not dropped: %v", all)
	}
}

func TestPostgresVectorAndPipeline(t *testing.T) {
	pool, suffix, ctx := testPool(t)
	kvTable := "goretrieve_test_pipe_kv_" + suffix
	vecTable := "goretrieve_test_pipe_vec_" + suffix
	kv, err := NewKV(ctx, pool, kvTable)
	if err != nil {
		t.Fatal(err)
	}
	vec, err := NewVectorStore(ctx, pool, vecTable, 8)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() {
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+kv.table)
		_, _ = pool.Exec(context.Background(), "DROP TABLE IF EXISTS "+vec.table)
	})

	emb := &chunking.FakeEmbedder{Dim: 8}
	pipeline, err := chunking.NewPipeline(chunking.PipelineConfig{
		KV:       kv,
		Vector:   vec,
		Embedder: emb,
	})
	if err != nil {
		t.Fatal(err)
	}
	res, err := pipeline.ProcessDocument(ctx, chunking.DocumentInput{
		DocID:          "docpg",
		FilePath:       "a.txt",
		ParseFormat:    chunking.ParseFormatRaw,
		Content:        "abcdefghij",
		ProcessOptions: "F",
		ChunkOptions: map[string]any{
			"chunk_token_size":         4,
			"chunk_overlap_token_size": 0,
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	if len(res.Chunks) != 3 {
		t.Fatalf("unexpected result: %+v", res)
	}
	data, ok, err := kv.Get(ctx, chunking.NSDocStatus, "docpg")
	if err != nil {
		t.Fatal(err)
	}
	if !ok {
		t.Fatal("doc_status record missing")
	}
	var status chunking.DocStatusRecord
	if err := json.Unmarshal(data, &status); err != nil {
		t.Fatal(err)
	}
	if status.Status != chunking.StatusProcessed {
		t.Fatalf("status = %s", status.Status)
	}
	hits, err := vec.Query(ctx, chunking.NSChunksVDB, mustEmbed(t, emb, res.Chunks[status.ChunksList[0]].Content), 2, chunking.VectorFilter{"full_doc_id": "docpg"})
	if err != nil {
		t.Fatal(err)
	}
	if len(hits) == 0 || hits[0].Metadata["full_doc_id"] != "docpg" {
		t.Fatalf("unexpected hits: %+v", hits)
	}
}

func mustEmbed(t *testing.T, emb *chunking.FakeEmbedder, text string) []float32 {
	t.Helper()
	v, err := emb.Embed(context.Background(), []string{text})
	if err != nil {
		t.Fatal(err)
	}
	return v[0]
}
