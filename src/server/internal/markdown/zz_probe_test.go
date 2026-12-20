package markdown_test

import (
	"encoding/json"
	"os"
	"testing"

	"github.com/yamatt/wonky/src/server/internal/markdown"
)

func TestDump(t *testing.T) {
	raw, err := os.ReadFile("/tmp/claude-1000/s/351244752218/scratchpad/sources.json")
	if err != nil {
		t.Fatal(err)
	}
	var sources []string
	if err := json.Unmarshal(raw, &sources); err != nil {
		t.Fatal(err)
	}
	type row struct {
		Source string `json:"source"`
		HTML   string `json:"html"`
	}
	out := make([]row, 0, len(sources))
	for _, s := range sources {
		out = append(out, row{s, markdown.Render(s)})
	}
	b, _ := json.MarshalIndent(out, "", "  ")
	os.WriteFile("/tmp/claude-1000/s/351244752218/scratchpad/go-out.json", b, 0o644)
}
