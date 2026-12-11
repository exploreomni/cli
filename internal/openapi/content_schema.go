package openapi

import (
	"fmt"
	"regexp"
	"strings"

	"github.com/pb33f/libopenapi/datamodel/high/base"
)

// ContentSchemaRef identifies a named component describing the decoded contents
// of a request body or one of its top-level fields. When is the OpenAPI "if"
// schema that selects it, including any filename const or pattern.
type ContentSchemaRef struct {
	Name             string `json:"name"`
	Ref              string `json:"$ref"`
	Field            string `json:"field,omitempty"`
	ContentMediaType string `json:"contentMediaType,omitempty"`
	When             any    `json:"when,omitempty"`
	target           *base.SchemaProxy
}

type contentSchemaRefs []ContentSchemaRef

func requestContentSchemas(root *base.SchemaProxy) contentSchemaRefs {
	var refs contentSchemaRefs
	refs.collect(root, nil)
	// Two encoded fields can use the same filename rule for different payloads.
	// Keep every listed name selectable, in declaration order.
	used := make(map[string]string, len(refs))
	for i, r := range refs {
		name := r.Name
		for n := 2; used[name] != "" && used[name] != r.Ref; n++ {
			name = fmt.Sprintf("%s-%d", r.Name, n)
		}
		refs[i].Name = name
		used[name] = r.Ref
	}
	return refs
}

// allOf keeps the same instance location. Preserve each condition together
// with its then branch before the request-body describer flattens allOf.
func (refs *contentSchemaRefs) collect(proxy *base.SchemaProxy, seen map[string]bool) {
	if proxy == nil {
		return
	}
	if proxy.IsReference() {
		ref := proxy.GetReference()
		if seen[ref] {
			return
		}
		seen = cloneSeen(seen, ref)
	}
	s := proxy.Schema()
	if s == nil {
		return
	}
	refs.addFields(s, nil, "")
	if s.If != nil && s.Then != nil && s.Then.Schema() != nil {
		refs.addFields(s.Then.Schema(), decodeNode(s.If.GetValueNode()), fileKind(s.If.Schema()))
	}
	for _, member := range s.AllOf {
		refs.collect(member, seen)
	}
}

// Match a literal filename suffix such as \.composite_topic$. More complex
// regexes still appear in the listing and use a name derived from the ref.
var fileSuffixPattern = regexp.MustCompile(`^\\\.(\w+)\$$`)

func fileKind(condition *base.Schema) string {
	if condition == nil || condition.Properties == nil {
		return ""
	}
	file := condition.Properties.GetOrZero("fileName")
	if file == nil || file.Schema() == nil {
		return ""
	}
	s := file.Schema()
	if name, ok := decodeNode(s.Const).(string); ok && name != "" {
		return name
	}
	if match := fileSuffixPattern.FindStringSubmatch(s.Pattern); match != nil {
		return match[1]
	}
	return ""
}

func (refs *contentSchemaRefs) addFields(s *base.Schema, when any, kind string) {
	refs.add("", s, when, kind)
	for name, prop := range s.Properties.FromOldest() {
		refs.add(name, prop.Schema(), when, kind)
	}
}

func (refs *contentSchemaRefs) add(field string, s *base.Schema, when any, kind string) {
	if s == nil || s.ContentSchema == nil || !s.ContentSchema.IsReference() {
		return
	}
	ref := s.ContentSchema.GetReference()
	name, ok := strings.CutPrefix(ref, "#/components/schemas/")
	if !ok || name == "" || strings.Contains(name, "/") {
		return
	}
	if kind == "" {
		kind = canonicalName(name)
	}
	*refs = append(*refs, ContentSchemaRef{
		Name: kind, Ref: ref, Field: field, ContentMediaType: s.ContentMediaType,
		When: when, target: s.ContentSchema,
	})
}

func (refs contentSchemaRefs) names() []string {
	names := make(map[string]bool, len(refs))
	for _, ref := range refs {
		names[ref.Name] = true
	}
	return sortedKeys(names)
}

func (refs contentSchemaRefs) selectComponent(name, flag string) (*base.SchemaProxy, error) {
	for _, ref := range refs {
		if ref.Name == name {
			return ref.target, nil
		}
	}
	return nil, fmt.Errorf("--%s: unknown content schema %q; available: %s", flag, name, strings.Join(refs.names(), ", "))
}
