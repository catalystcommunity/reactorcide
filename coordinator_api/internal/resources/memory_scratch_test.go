package resources

import (
	"strings"
	"testing"
)

func TestParseMemoryScratch(t *testing.T) {
	block := func(limit string, items ...any) map[string]any {
		raw := map[string]any{"memory_scratch": items}
		if limit != "" {
			raw["memory"] = map[string]any{"limit": limit}
		}
		return raw
	}
	item := func(path string, size any) map[string]any { return map[string]any{"path": path, "size": size} }

	got, err := ParseMemoryScratch(block("24Gi", item("/scratch/target", "12Gi"), item("/job", "2Gi")))
	if err != nil || len(got) != 2 || got[0] != (MemoryScratch{Path: "/scratch/target", Size: "12Gi"}) {
		t.Fatalf("got %v, %v", got, err)
	}
	if got, err := ParseMemoryScratch(map[string]any{"cpu": map[string]any{"limit": "2"}}); err != nil || got != nil {
		t.Fatalf("no block: %v, %v", got, err)
	}
	if _, _, _, err := ParseResources(block("24Gi", item("/scratch", "1Gi"))); err != nil {
		t.Fatalf("ParseResources refuses the block: %v", err)
	}

	for name, test := range map[string]struct {
		raw  map[string]any
		want string
	}{
		"no memory limit":    {block("", item("/scratch", "1Gi")), "needs resources.memory.limit"},
		"as large as memory": {block("4Gi", item("/a", "2Gi"), item("/b", "2Gi")), "must be less than the memory limit"},
		"relative path":      {block("4Gi", item("target", "1Gi")), "clean absolute path"},
		"root":               {block("4Gi", item("/", "1Gi")), "clean absolute path"},
		"unclean path":       {block("4Gi", item("/a/../etc", "1Gi")), "clean absolute path"},
		"mount separator":    {block("4Gi", item("/a:/etc", "1Gi")), "clean absolute path"},
		"in the workspace":   {block("4Gi", item("/job/src/target", "1Gi")), "in the workspace"},
		"system directory":   {block("4Gi", item("/etc/x", "1Gi")), "system directory"},
		"over a system path": {block("4Gi", item("/var", "1Gi")), "system directory"},
		"overlap":            {block("4Gi", item("/a", "1Gi"), item("/a/b", "1Gi")), "overlap"},
		"no size":            {block("4Gi", map[string]any{"path": "/a"}), "size is required"},
		"zero size":          {block("4Gi", item("/a", "0")), "memory_scratch"},
		"bad size":           {block("4Gi", item("/a", "lots")), "size"},
		"unknown field":      {block("4Gi", map[string]any{"path": "/a", "size": "1Gi", "medium": "x"}), "unknown field"},
		"not a list":         {map[string]any{"memory_scratch": item("/a", "1Gi")}, "must be a list"},
	} {
		if _, err := ParseMemoryScratch(test.raw); err == nil || !strings.Contains(err.Error(), test.want) {
			t.Errorf("%s: error %v, want %q", name, err, test.want)
		}
	}
}
