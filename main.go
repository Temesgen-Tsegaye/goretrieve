package main

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"os"
	"path/filepath"

	"github.com/google/uuid"
)

type extracted struct {
	Content  string `json:"content"`
	FilePath string `json:"filePath"`
}

var allExtracted = make(map[string]extracted)
// allExtracted = make(map[string]extracted) this is invalid 

func retrive_contents_text() {
	path := filepath.Join("input_files", "annual_report.docx")

	file, err := os.Open(path)
	if err != nil {
		log.Fatalf("opening file: %v", err)
	}
	defer file.Close()

	buf := make([]byte, 4096)
	content := ""

	for {
		n, err := file.Read(buf)

		if n > 0 {
			fmt.Print(string(buf[:n]))
			content += string(buf[:n])
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			log.Fatalf("reading file: %v", err)
		}
	}

	docid := "doc" + uuid.NewString()
	if err := update_map(docid, content, path); err != nil {
		log.Fatalf("updating map: %v", err)
	}
}

func update_map(docid string, content string, filePath string) error {
	jsonPath := filepath.Join("extracted", "extracted.json")

	// Load whatever was already saved on disk, if anything.
	data, err := os.ReadFile(jsonPath)
	if err != nil {
		if !os.IsNotExist(err) {
			return err
		}
	} else if len(data) > 0 {
		if err := json.Unmarshal(data, &allExtracted); err != nil {
			return err
		}
	}

	allExtracted[docid] = extracted{Content: content, FilePath: filePath}

	data, err = json.MarshalIndent(allExtracted, "", "  ")
	if err != nil {
		return err
	}

	return os.WriteFile(jsonPath, data, 0644)
}

func main() {
	retrive_contents_text()
}
