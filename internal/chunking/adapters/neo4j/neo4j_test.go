package neo4j

import (
	"context"
	"fmt"
	"os"
	"strings"
	"testing"
	"time"

	"goretrieve/internal/chunking"
)

func TestNeo4jGraphStoreIntegration(t *testing.T) {
	uri := strings.TrimSpace(os.Getenv("GORETRIEVE_TEST_NEO4J_URI"))
	if uri == "" {
		t.Skip("GORETRIEVE_TEST_NEO4J_URI not set")
	}
	ctx := context.Background()
	username := os.Getenv("NEO4J_USERNAME")
	if username == "" {
		username = "neo4j"
	}
	password := os.Getenv("NEO4J_PASSWORD")
	if password == "" {
		password = "goretrieve-dev-password"
	}
	store, err := New(ctx, Config{URI: uri, Username: username, Password: password, Database: os.Getenv("NEO4J_DATABASE")})
	if err != nil {
		t.Fatal(err)
	}
	defer store.Close(ctx)
	project := fmt.Sprintf("test_%d", time.Now().UnixNano())
	defer store.DropProject(ctx, project)

	if err := store.UpsertGraph(ctx, project, []chunking.Entity{
		{Name: "Alice", Type: "person", Description: "Engineer", SourceIDs: []string{"c1"}, FilePaths: []string{"a.txt"}},
		{Name: "Bob", Type: "person", SourceIDs: []string{"c1"}},
	}, []chunking.Relation{
		{Source: "Alice", Target: "Bob", Description: "reports to", Weight: 2, SourceIDs: []string{"c1"}},
	}); err != nil {
		t.Fatal(err)
	}
	if err := store.UpsertGraph(ctx, project, []chunking.Entity{
		{Name: "alice", Description: "Lead", SourceIDs: []string{"c2"}},
	}, nil); err != nil {
		t.Fatal(err)
	}
	entities, relations, err := store.GetNeighbors(ctx, project, []string{"bob"}, 1)
	if err != nil {
		t.Fatal(err)
	}
	if len(entities) != 2 || len(relations) != 1 {
		t.Fatalf("neighbors entities=%+v relations=%+v", entities, relations)
	}
	if len(entities[0].SourceIDs)+len(entities[1].SourceIDs) != 3 {
		t.Fatalf("merged source ids = %+v", entities)
	}
	if err := store.DeleteSources(ctx, project, []string{"c1", "c2"}); err != nil {
		t.Fatal(err)
	}
	if got, _ := store.ListEntities(ctx, project); len(got) != 0 {
		t.Fatalf("entities after delete = %+v", got)
	}
}
