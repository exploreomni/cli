package openapi

import (
	"fmt"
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
	refs.addFields(s, nil)
	if s.If != nil && s.Then != nil && s.Then.Schema() != nil {
		refs.addFields(s.Then.Schema(), decodeNode(s.If.GetValueNode()))
	}
	for _, member := range s.AllOf {
		refs.collect(member, seen)
	}
}

func (refs *contentSchemaRefs) addFields(s *base.Schema, when any) {
	refs.add("", s, when)
	for name, prop := range s.Properties.FromOldest() {
		refs.add(name, prop.Schema(), when)
	}
}

func (refs *contentSchemaRefs) add(field string, s *base.Schema, when any) {
	if s == nil || s.ContentSchema == nil || !s.ContentSchema.IsReference() {
		return
	}
	ref := s.ContentSchema.GetReference()
	name, ok := strings.CutPrefix(ref, "#/components/schemas/")
	if !ok || name == "" || strings.Contains(name, "/") {
		return
	}
	*refs = append(*refs, ContentSchemaRef{
		Name: name, Ref: ref, Field: field, ContentMediaType: s.ContentMediaType,
		When: when, target: s.ContentSchema,
	})
}

func (refs contentSchemaRefs) selectComponent(name, flag string) (*base.SchemaProxy, error) {
	if len(refs) == 0 {
		return nil, fmt.Errorf("--%s: this request body declares no named content schemas", flag)
	}
	available := make(map[string]bool)
	for _, ref := range refs {
		if ref.Name == name {
			return ref.target, nil
		}
		available[ref.Name] = true
	}
	return nil, fmt.Errorf("--%s: unknown content schema %q; available: %s", flag, name, strings.Join(sortedKeys(available), ", "))
}
