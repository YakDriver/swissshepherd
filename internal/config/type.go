// Copyright IBM Corp. 2019, 2026
// SPDX-License-Identifier: MPL-2.0

package config

import (
	"fmt"
	"slices"
	"strings"
)

// SectionName identifies a doc section in a Type's section spec.
//
// Canonical names — title, signature, example, arguments, attributes,
// timeouts, import — each correspond to a recognized field on doc.Sections
// (or, in the case of title, a parser-level structure). Any other lowercase
// snake_case identifier is treated as a custom section name; the heading
// text defaults to title-casing it (e.g. "usage_notes" → "Usage Notes")
// and is matched against doc.Sections.UnknownHeadings rather than a typed field.
type SectionName string

// Recognized section names. The order of these constants matches the
// canonical AWS provider doc structure but is not load-bearing — the Type's
// section blocks determine order.
const (
	SectionTitle      SectionName = "title"
	SectionSignature  SectionName = "signature"
	SectionExample    SectionName = "example"
	SectionArguments  SectionName = "arguments"
	SectionAttributes SectionName = "attributes"
	SectionTimeouts   SectionName = "timeouts"
	SectionImport     SectionName = "import"
)

// AllSectionNames lists every recognized section. Used for config validation
// and for the section_presence rule's "unknown sections" check.
var AllSectionNames = []SectionName{
	SectionTitle,
	SectionSignature,
	SectionExample,
	SectionArguments,
	SectionAttributes,
	SectionTimeouts,
	SectionImport,
}

// IsValid reports whether n is a syntactically valid section name. Any
// non-empty lowercase snake_case identifier is accepted; the canonical
// seven (title, signature, example, arguments, attributes, timeouts,
// import) get special parser support and content rules, while any other
// name is a custom section the user has opted into via Type.Sections.
func (n SectionName) IsValid() bool {
	if n == "" {
		return false
	}
	for _, r := range n {
		switch {
		case r >= 'a' && r <= 'z':
		case r >= '0' && r <= '9':
		case r == '_':
		default:
			return false
		}
	}
	return true
}

// IsCanonical reports whether n is one of the seven sections with parser
// support and dedicated content rules. Use this to distinguish custom
// sections (declared by the user) from sections the parser tracks as
// fields on doc.Sections.
func (n SectionName) IsCanonical() bool {
	return slices.Contains(AllSectionNames, n)
}

// HeadingText returns the heading text the type expects for section n: the
// type's arguments_heading or attributes_heading when set, otherwise the
// custom section's heading_text when set, otherwise SectionName.HeadingText.
func (t *Type) HeadingText(n SectionName) string {
	switch {
	case n == SectionArguments && t.ArgumentsHeading != "":
		return t.ArgumentsHeading
	case n == SectionAttributes && t.AttributesHeading != "":
		return t.AttributesHeading
	}
	if !n.IsCanonical() {
		for _, spec := range t.Sections {
			if spec.SectionName() == n && spec.HeadingText != "" {
				return spec.HeadingText
			}
		}
	}
	return n.HeadingText()
}

// HeadingText returns the canonical "## <text>" heading for the section.
// For canonical names, the heading text is fixed by Terraform provider
// docs convention. For custom names, the snake_case identifier is
// converted to Title Case ("usage_notes" → "Usage Notes").
func (n SectionName) HeadingText() string {
	switch n {
	case SectionTitle:
		return "<title>"
	case SectionSignature:
		return "Signature"
	case SectionExample:
		return "Example Usage"
	case SectionArguments:
		return "Argument Reference"
	case SectionAttributes:
		return "Attribute Reference"
	case SectionTimeouts:
		return "Timeouts"
	case SectionImport:
		return "Import"
	}
	// Custom section — title-case the snake_case name. Empty segments
	// from leading, trailing, or duplicate underscores are dropped so
	// the rendered heading text never contains leading/trailing/double
	// spaces (e.g. "_underscore" → "Underscore", not " Underscore").
	rawParts := strings.Split(string(n), "_")
	parts := rawParts[:0]
	for _, p := range rawParts {
		if p == "" {
			continue
		}
		parts = append(parts, strings.ToUpper(p[:1])+p[1:])
	}
	return strings.Join(parts, " ")
}

// SectionSpec declares one section's place in a Type's canonical doc
// structure. The order of SectionSpec entries on a Type IS the expected
// section order; section_presence enforces that order when its
// enforce_order option is set.
//
// Required = true means the section must be present.
// Forbidden = true means the section must be absent.
// Both true is a config error; both false means "optional" (allowed but
// not required).
type SectionSpec struct {
	Name        string `hcl:"name,label"`
	Required    bool   `hcl:"required,optional"`
	Forbidden   bool   `hcl:"forbidden,optional"`
	HeadingText string `hcl:"heading_text,optional"`
}

// SectionName returns Name typed as a SectionName for use in checks.
func (s SectionSpec) SectionName() SectionName {
	return SectionName(s.Name)
}

// Type describes one category of provider documentation — resource, data
// source, ephemeral, function, list resource, action, guide, index, or a
// provider-specific extension.
//
// The Type block in HCL captures everything swissshepherd needs to know about
// a category *except* the check logic itself: where docs live on disk, where
// the category's schema lives in the provider schema JSON, and what
// conventions rules should apply. Defaults for the Terraform-standard
// categories are embedded; users can add new types or override defaults by
// name.
type Type struct {
	Name string `hcl:"name,label"`

	// SchemaKind ties this Type to a schema-accessor registered in
	// internal/schema. The built-in accessors are: "resource", "data_source",
	// "ephemeral", "function", "list_resource", "action", and "none" (for
	// content-only categories like guides and the index).
	SchemaKind string `hcl:"schema_kind"`

	// WebsitePaths is a list of templates for resolving a target's doc file.
	// Each template uses "{name}" as the placeholder for the
	// provider-prefix-stripped target name (e.g., "instance" for
	// "aws_instance"). Templates are tried in order; the first existing file
	// wins. Supporting multiple templates lets a single type handle both
	// registry ("docs/resources/{name}.md") and legacy
	// ("website/docs/r/{name}.html.markdown") layouts simultaneously.
	WebsitePaths []string `hcl:"website_paths"`

	// TitlePrefix is the allowed "<Kind>: " prefix for the level-1 heading of
	// this type's doc. Empty means no title constraint (used for guides).
	TitlePrefix string `hcl:"title_prefix,optional"`

	// ArgumentsBylines is the set of paragraph texts allowed immediately
	// under "## Argument Reference". Empty means no byline constraint.
	ArgumentsBylines []string `hcl:"arguments_bylines,optional"`

	// AttributesBylines is the analogous set for "## Attribute Reference".
	AttributesBylines []string `hcl:"attributes_bylines,optional"`

	// ArgumentsHeading is the level-2 heading text of the arguments section,
	// e.g. "Arguments" for functions or "Schema" for tfplugindocs docs.
	// Empty means "Argument Reference". In the reference doc style, any
	// heading beginning with "Argument" is also read as the arguments section,
	// so "Arguments Reference" keeps working.
	ArgumentsHeading string `hcl:"arguments_heading,optional"`

	// AttributesHeading is the analogous heading for the attributes section.
	// Empty means "Attribute Reference"; in the reference doc style any
	// heading beginning with "Attribute" also counts.
	AttributesHeading string `hcl:"attributes_heading,optional"`

	// TitleFormat, when set, is the exact level-1 heading text expected,
	// with {name} standing for the target name, e.g. "{name} (Resource)".
	// It replaces the "<title_prefix>: " check.
	TitleFormat string `hcl:"title_format,optional"`

	// AllowMissingArgumentsByline relaxes the byline requirement — useful
	// for categories where the section header alone is enough.
	AllowMissingArgumentsByline bool `hcl:"allow_missing_arguments_byline,optional"`

	// Sections declares the canonical doc structure for this type. The order
	// of section blocks here IS the expected order in the doc file. Each
	// section block accepts:
	//   - required = true   → section must be present
	//   - forbidden = true  → section must be absent
	//   - both unset        → section is optional (allowed, not required)
	//   - both set          → config error
	//
	// section_presence reads this to enforce presence and (when its
	// enforce_order option is true) order.
	Sections []SectionSpec `hcl:"section,block"`

	// Frontmatter field requirements. FrontmatterRequire fields must be
	// present; FrontmatterForbid fields must be absent. The overlap is a
	// config error.
	FrontmatterRequire []string `hcl:"frontmatter_require,optional"`
	FrontmatterForbid  []string `hcl:"frontmatter_forbid,optional"`

	// RegionAware declares whether the enhanced-region argument check
	// applies to this type. Functions, actions, and guides are typically
	// not region-aware.
	RegionAware bool `hcl:"region_aware,optional"`
}

// Validate enforces the non-HCL constraints on a single Type: schema_kind
// must be non-empty, at least one website_path must be set, sections must
// reference known names with no duplicates and no required+forbidden
// conflict, and FrontmatterRequire and FrontmatterForbid must not list the
// same field.
func (t *Type) Validate() error {
	if t.Name == "" {
		return fmt.Errorf("type block has no name label")
	}
	if t.SchemaKind == "" {
		return fmt.Errorf("type %q: schema_kind is required", t.Name)
	}
	if len(t.WebsitePaths) == 0 {
		return fmt.Errorf("type %q: website_paths must list at least one template", t.Name)
	}
	// {name} is not required: types like "index" resolve to a single fixed
	// file ("docs/index.md") rather than one file per schema entry.

	seenSection := make(map[string]bool, len(t.Sections))
	for _, s := range t.Sections {
		if !s.SectionName().IsValid() {
			return fmt.Errorf("type %q: section %q is not a valid section name; expected lowercase snake_case (e.g. \"arguments\", \"usage_notes\")",
				t.Name, s.Name)
		}
		if seenSection[s.Name] {
			return fmt.Errorf("type %q: section %q declared more than once", t.Name, s.Name)
		}
		seenSection[s.Name] = true
		if s.Required && s.Forbidden {
			return fmt.Errorf("type %q: section %q has both required and forbidden set", t.Name, s.Name)
		}
		if s.HeadingText != "" && s.SectionName().IsCanonical() {
			return fmt.Errorf("type %q: section %q: heading_text is only supported for custom sections", t.Name, s.Name)
		}
	}

	for _, f := range t.FrontmatterRequire {
		if slices.Contains(t.FrontmatterForbid, f) {
			return fmt.Errorf("type %q: %q appears in both frontmatter_require and frontmatter_forbid",
				t.Name, f)
		}
	}

	return nil
}

// validateSectionHeadings rejects a custom section whose heading, explicit or
// title-cased from its name, the parser would assign to a canonical section
// or another custom section also has.
func (t *Type) validateSectionHeadings(tfplugindocs bool) error {
	owner := make(map[string]string, len(t.Sections))
	for _, spec := range t.Sections {
		n := spec.SectionName()
		if n.IsCanonical() {
			continue
		}
		text := t.HeadingText(n)
		if t.canonicalHeading(text, tfplugindocs) {
			return fmt.Errorf("type %q: section %q: heading %q matches a canonical section", t.Name, spec.Name, text)
		}
		if prev, ok := owner[text]; ok {
			return fmt.Errorf("type %q: sections %q and %q have the same heading text %q", t.Name, prev, spec.Name, text)
		}
		owner[text] = spec.Name
	}
	return nil
}

// canonicalHeading reports whether doc.ParseWithOptions classifies an H2 with
// this text as a canonical section rather than an unknown heading. It mirrors
// the parser's H2 classification; TestLoad_CanonicalHeadingsMatchParser fails
// if the two disagree.
func (t *Type) canonicalHeading(text string, tfplugindocs bool) bool {
	if (t.ArgumentsHeading != "" && text == t.ArgumentsHeading) || (t.AttributesHeading != "" && text == t.AttributesHeading) {
		return true
	}
	if !tfplugindocs && (strings.HasPrefix(text, "Argument") || strings.HasPrefix(text, "Attribute")) {
		return true
	}
	for _, n := range AllSectionNames {
		switch n {
		case SectionTitle, SectionArguments, SectionAttributes:
			continue // H1, or classified above
		}
		if text == n.HeadingText() {
			return true
		}
	}
	return false
}

// ResolveDocPath expands a type's website_paths templates for the given
// target name, returning every candidate path in order. Callers typically
// try each until one exists. `providerPrefix` is stripped from `target` so
// "aws_instance" with providerPrefix "aws" yields the candidates for
// "instance".
func (t *Type) ResolveDocPath(target, providerPrefix string) []string {
	short := strings.TrimPrefix(target, providerPrefix+"_")
	out := make([]string, len(t.WebsitePaths))
	for i, tmpl := range t.WebsitePaths {
		out[i] = strings.ReplaceAll(tmpl, "{name}", short)
	}
	return out
}

// mergeTypes returns the result of folding user-provided types on top of
// defaults: user types with the same name as a default replace the default
// wholesale, and new user-named types are appended. The returned slice
// preserves the order (defaults first, then new user types by original
// input order) so diagnostics stay predictable.
func mergeTypes(defaults, user []Type) []Type {
	out := make([]Type, 0, len(defaults)+len(user))
	userByName := make(map[string]Type, len(user))
	userOrder := make([]string, 0, len(user))
	for _, t := range user {
		if _, seen := userByName[t.Name]; !seen {
			userOrder = append(userOrder, t.Name)
		}
		userByName[t.Name] = t
	}

	seen := make(map[string]bool, len(defaults))
	for _, d := range defaults {
		if override, ok := userByName[d.Name]; ok {
			out = append(out, override)
		} else {
			out = append(out, d)
		}
		seen[d.Name] = true
	}
	for _, name := range userOrder {
		if !seen[name] {
			out = append(out, userByName[name])
		}
	}
	return out
}

// GetType returns the Type with the given name, or nil when no such Type is
// defined. The lookup is linear — the slice is small (a handful of entries
// in practice), and linear keeps the return ordering stable.
func (c *Config) GetType(name string) *Type {
	for i := range c.Types {
		if c.Types[i].Name == name {
			return &c.Types[i]
		}
	}
	return nil
}

// TypeNames returns the names of all loaded types, in config order.
func (c *Config) TypeNames() []string {
	names := make([]string, len(c.Types))
	for i, t := range c.Types {
		names[i] = t.Name
	}
	return names
}
