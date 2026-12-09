package openapi

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestContentSchemaDiscovery(t *testing.T) {
	fixture, err := os.ReadFile("testdata/content-schema.yaml")
	if err != nil {
		t.Fatal(err)
	}
	discover := func(t *testing.T, args ...string) SchemaDoc {
		t.Helper()
		doc, err := execSchema(t, string(fixture), append([]string{"save", "--schema"}, args...)...)
		if err != nil {
			t.Fatal(err)
		}
		return doc
	}

	t.Run("filename rules and serialized field", func(t *testing.T) {
		full := discover(t)
		field := discover(t, "--field", "yaml")
		if !reflect.DeepEqual(full.ContentSchemas, field.ContentSchemas) || len(field.ContentSchemas) != 2 {
			t.Fatalf("contentSchemas for body = %+v, for yaml = %+v", full.ContentSchemas, field.ContentSchemas)
		}
		for i, name := range []string{"Relationships", "View"} {
			r := field.ContentSchemas[i]
			if r.Name != name || r.Ref != "#/components/schemas/"+name || r.Field != "yaml" || r.ContentMediaType != "application/yaml" {
				t.Errorf("entry %d = %+v", i, r)
			}
			condition := r.When.(map[string]any)["properties"].(map[string]any)["fileName"]
			want := map[string]any{"const": "relationships"}
			if name == "View" {
				want = map[string]any{"type": "string", "pattern": `\.view$`}
			}
			if !reflect.DeepEqual(condition, want) {
				t.Errorf("%s filename condition = %v, want %v", name, condition, want)
			}
		}
		if field.Body.(map[string]any)["type"] != "string" {
			t.Errorf("yaml wire schema = %v", field.Body)
		}
		if _, ok := full.Example.(map[string]any)["yaml"].(string); !ok {
			t.Errorf("request example = %v", full.Example)
		}
	})

	t.Run("selection, field traversal and depth", func(t *testing.T) {
		array := discover(t, "--content-schema", "Relationships", "--depth", "0")
		body := array.Body.(map[string]any)
		if array.ContentSchema != "Relationships" || body["type"] != "array" || body["items"].(map[string]any)["note"] != depthNote {
			t.Fatalf("selected array = %+v", array)
		}
		drilled := discover(t, "--content-schema", "View", "--field", "dimensions.sql")
		if drilled.Field != "dimensions.sql" || drilled.Body.(map[string]any)["description"] != "Dimension SQL" {
			t.Errorf("drilled view = %+v", drilled)
		}
	})

	t.Run("selection errors", func(t *testing.T) {
		_, err := execSchema(t, string(fixture), "save", "--schema", "--content-schema", "SaveBody")
		if err == nil || !strings.Contains(err.Error(), "available: Relationships, View") {
			t.Errorf("unlisted component error = %v", err)
		}
		_, err = execSchema(t, string(fixture), "save", "id", "--content-schema", "View")
		if err == nil || !strings.Contains(err.Error(), "--content-schema requires --schema") {
			t.Errorf("without --schema: %v", err)
		}
	})
}
