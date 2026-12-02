// Copyright IBM Corp. 2019, 2026
// SPDX-License-Identifier: MPL-2.0

package config

import (
	"bufio"
	_ "embed"
	"fmt"
	"os"
	"slices"
	"strings"

	"github.com/hashicorp/hcl/v2"
	"github.com/hashicorp/hcl/v2/hclsimple"
	"github.com/hashicorp/hcl/v2/hclsyntax"
)

const DefaultConfigFile = ".swissshepherd.hcl"

//go:embed defaults.hcl
var defaultsHCL []byte

//go:embed defaults_tfplugindocs.hcl
var defaultsTfplugindocsHCL []byte

// Config is the top-level configuration for swissshepherd.
type Config struct {
	ProviderSource string `hcl:"provider_source,optional"`
	ProviderDir    string `hcl:"provider_dir,optional"`
	SchemaJSON     string `hcl:"schema_json,optional"`

	// IgnoreContentsCheck suppresses all schema+doc rule findings for the
	// listed target names. Useful for deprecated/removed resources whose docs
	// are intentionally minimal stubs.
	IgnoreContentsCheck     []string `hcl:"ignore_contents_check,optional"`
	IgnoreContentsCheckFile string   `hcl:"ignore_contents_check_file,optional"`

	// FileAliases maps a schema target name to the doc target name used for
	// path resolution. Keys can be plain names (apply to all types) or
	// type-qualified as "type/name" (e.g. "list_resource/aws_ebs_volume").
	FileAliases map[string]string `hcl:"file_aliases,optional"`

	// Types defines every documentation category swissshepherd knows about.
	// A set of standard types (resource, data_source, ephemeral, function,
	// list_resource, action, guide, index) ships embedded; user blocks with
	// the same name replace defaults wholesale, new names add new types.
	Types []Type `hcl:"type,block"`

	// DocStyle names the shape of the provider's doc pages: "reference"
	// (default; ## Argument Reference and ## Attribute Reference with inline
	// (Required)/(Optional) labels, as in the AWS, Google, and Azure
	// providers) or "tfplugindocs" (the ## Schema section and "<name>
	// (Resource)" titles that terraform-plugin-docs generates). It selects
	// the embedded default types and how the reference section is read
	// (docs/rules/doc-style.md).
	DocStyle string `hcl:"doc_style,optional"`

	Checks []CheckConfig `hcl:"check,block"`
}

// Doc styles accepted by DocStyle.
const (
	DocStyleReference    = "reference"
	DocStyleTfplugindocs = "tfplugindocs"
)

// Tfplugindocs reports whether the provider's docs use the tfplugindocs
// style.
func (c *Config) Tfplugindocs() bool { return c.DocStyle == DocStyleTfplugindocs }

// CheckConfig represents a single check block in the config.
type CheckConfig struct {
	Name string `hcl:"name,label"`

	// Enabled is nil when the block omits "enabled". A pointer, so an
	// omitted value keeps the check's default instead of reading as false
	// (#118). Use IsCheckEnabled rather than reading it directly.
	Enabled *bool `hcl:"enabled,optional"`

	// Severity, when set ("error" or "warning"), replaces the severity of
	// every finding the check reports, including checks that mix the two
	// (check.OverrideSeverity). Empty keeps each finding's own severity.
	Severity string `hcl:"severity,optional"`

	// BlockHeadingStyles defines templates for recognizing block headings.
	// Use {Block} as placeholder for the block name (snake_case).
	// Use {Title} as placeholder for title-case name (converted to snake_case).
	// Default: ["`{Block}` Block", "{Block} Block", "`{Block}`", "{Block}", "{Title}"]
	BlockHeadingStyles []string `hcl:"block_heading_styles,optional"`

	// PreferBlockHeadingStyles defines the target heading format(s).
	// When a block heading matches an accepted style but not a preferred style,
	// a warning is emitted suggesting the preferred format.
	PreferBlockHeadingStyles []string `hcl:"prefer_block_heading_styles,optional"`

	// Path scoping — control which targets this check applies to.
	// Empty lists mean "all". When multiple allowlists are set, a target
	// must satisfy each populated axis:
	//
	//   - Types: include only targets whose type name is in this list.
	//   - Prefixes / Targets: a target's name must have one of the listed
	//     prefixes OR be listed exactly in Targets. (The two name-axis
	//     lists are OR'd together; they're two ways of saying "include
	//     these names".)
	//
	// IgnoreTargets subtracts unconditionally: a name in IgnoreTargets is
	// never checked even when allowlists include it. IgnoreTargetsFile is
	// the file form of the same list (one name per line; '#' starts a
	// comment; relative paths resolve against CWD like every other _file
	// option).
	Types             []string `hcl:"types,optional"`
	Prefixes          []string `hcl:"prefixes,optional"`
	Targets           []string `hcl:"targets,optional"`
	IgnoreTargets     []string `hcl:"ignore_targets,optional"`
	IgnoreTargetsFile string   `hcl:"ignore_targets_file,optional"`
	IgnorePrefixes    []string `hcl:"ignore_prefixes,optional"`

	// Frontmatter rule options. Set require_* to fail when a field is absent;
	// set forbid_* to fail when it is present. A field covered by both require
	// and forbid is a configuration error — require wins but emits both.
	RequireSubcategory   bool `hcl:"require_subcategory,optional"`
	RequirePageTitle     bool `hcl:"require_page_title,optional"`
	RequireDescription   bool `hcl:"require_description,optional"`
	RequireLayout        bool `hcl:"require_layout,optional"`
	ForbidSubcategory    bool `hcl:"forbid_subcategory,optional"`
	ForbidPageTitle      bool `hcl:"forbid_page_title,optional"`
	ForbidDescription    bool `hcl:"forbid_description,optional"`
	ForbidLayout         bool `hcl:"forbid_layout,optional"`
	ForbidSidebarCurrent bool `hcl:"forbid_sidebar_current,optional"`

	// Subcategory allowlist for the frontmatter rule. When non-empty, a
	// frontmatter subcategory value outside this list is reported. The allowlist
	// only fires when subcategory is actually present in the file — pair with
	// require_subcategory if absence should also fail.
	AllowSubcategories           []string `hcl:"allow_subcategories,optional"`
	AllowSubcategoriesFile       string   `hcl:"allow_subcategories_file,optional"`
	AllowEmptySubcategoryTargets []string `hcl:"allow_empty_subcategory_targets,optional"`

	// TitleSection rule options.
	//
	// AllowPrefixes replaces the default set of permitted level-1 heading
	// prefixes ("Action", "Data Source", "Ephemeral", "Function",
	// "List Resource", "Resource"). Leave empty to use the default.
	AllowPrefixes []string `hcl:"allow_prefixes,optional"`

	// Completeness rule options.
	IgnoreDeprecated    *bool    `hcl:"ignore_deprecated,optional"`
	ImplicitAttributes  []string `hcl:"implicit_attributes,optional"`
	AllowPhantoms       []string `hcl:"allow_phantoms,optional"`
	SkipBlocks          []string `hcl:"skip_blocks,optional"`
	SkipBlocksFile      string   `hcl:"skip_blocks_file,optional"`
	AllowInlineReadOnly *bool    `hcl:"allow_inline_read_only,optional"`

	// AllowEitherSection lists Optional+Computed schema_docs fields that
	// may be documented in either reference section, as schema paths, bare
	// or qualified by type name ("data_source/tags").
	AllowEitherSection []string `hcl:"allow_either_section,optional"`

	// DescriptionStyle rule options.
	BadPrefixes []string `hcl:"bad_prefixes,optional"`

	// Gloss rule options. BannedGlosses maps a spelled-out phrase to its
	// recommended abbreviation, e.g. {"Amazon Resource Name" = "ARN"}. The
	// gloss check flags both the glossed form ("Amazon Resource Name (ARN)")
	// and the standalone phrase ("Amazon Resource Name") anywhere in the
	// document, recommending the abbreviation. There is no default list —
	// the check does nothing unless a provider configures this map.
	// SkipFrontmatter excludes the leading YAML frontmatter block from the
	// scan (useful because subcategory values come from a fixed taxonomy).
	BannedGlosses   map[string]string `hcl:"banned_glosses,optional"`
	SkipFrontmatter bool              `hcl:"skip_frontmatter,optional"`

	// ProseCasing rule options. EnforceCasing adds to (or, for a word whose
	// lowercase form the built-in default list already has, overrides the
	// casing of) the default list of words this check enforces the exact
	// casing of in doc prose, e.g. ["ARN", "VPC", "DynamoDB"]. IgnoreWords
	// removes a word from the merged (default ∪ EnforceCasing) list before
	// matching — the way to opt out of a default entry without forking the
	// whole list. A bare entry applies everywhere; a "target/word" entry
	// (docs/rules/prose-casing.md) applies to one target only.
	EnforceCasing []string `hcl:"enforce_casing,optional"`
	IgnoreWords   []string `hcl:"ignore_words,optional"`

	// FormatStyle rule options. nil means enabled (default true).
	NoCodeBlocks              *bool `hcl:"no_code_blocks,optional"`
	SingleLineAttrs           *bool `hcl:"single_line_attrs,optional"`
	UninterruptedLists        *bool `hcl:"uninterrupted_lists,optional"`
	AllowAttributeIndentation *bool `hcl:"allow_attribute_indentation,optional"`

	// SchemaDocsRule sub-check toggles. nil means enabled (default true).
	Coverage    *bool `hcl:"coverage,optional"`
	Ordering    *bool `hcl:"ordering,optional"`
	Description *bool `hcl:"description,optional"`
	Heading     *bool `hcl:"heading,optional"`
	Format      *bool `hcl:"format,optional"`
	Labels      *bool `hcl:"labels,optional"`
	Byline      *bool `hcl:"byline,optional"`
	Deprecated  *bool `hcl:"deprecated,optional"`

	// Overrides replace sub-check toggles for specific targets (schema_docs
	// only).
	Overrides []Override `hcl:"override,block"`

	// NestedObjectAttributes, when true, models object-typed attributes
	// (list(object({...})), set(object({...})), object({...})) as nested
	// blocks so their fields are covered and style-checked like nested-block
	// attributes. It also makes the doc parser capture the inline-indented
	// sub-bullets those fields are documented with. Default false (nil): the
	// fields are neither required nor style-checked, matching prior behavior.
	NestedObjectAttributes *bool `hcl:"nested_object_attributes,optional"`

	// SectionPresence rule options.
	// EnforceOrder requires sections to appear in the order declared on
	// the Type's section blocks. nil → enabled (strict by default).
	// AllowUnknownSections permits level-2 headings that are not in the
	// Type's section spec; otherwise each is reported as an error.
	// nil → disallowed (strict by default).
	EnforceOrder         *bool `hcl:"enforce_order,optional"`
	AllowUnknownSections *bool `hcl:"allow_unknown_sections,optional"`

	// ImportSection rule options.
	RequireIdentitySection *bool `hcl:"require_identity_section,optional"`

	// RequireImportBlock (import_section) requires the first import code
	// block to be a terraform import block. nil means true, except in the
	// tfplugindocs doc style, whose import example may be shell only.
	RequireImportBlock *bool `hcl:"require_import_block,optional"`

	// ExampleSection rule options.
	AllowLanguages []string `hcl:"allow_languages,optional"`

	// FileCheck rule options.
	MaxFileSize             int64    `hcl:"max_file_size,optional"`
	AllowExtensions         []string `hcl:"allow_extensions,optional"`
	AllowRegistryExtensions []string `hcl:"allow_registry_extensions,optional"`
	InlineLinks             *bool    `hcl:"inline_links,optional"`

	// DirectoryLayout rule options.
	IgnoreCdktf bool `hcl:"ignore_cdktf,optional"`

	// FileMatch rule options.
	RequireDoc        *bool    `hcl:"require_doc,optional"`
	RequireSchema     *bool    `hcl:"require_schema,optional"`
	MixedLayout       *bool    `hcl:"mixed_layout,optional"`
	IgnoreMissing     []string `hcl:"ignore_missing,optional"`
	IgnoreMissingFile string   `hcl:"ignore_missing_file,optional"`
	IgnoreExtra       []string `hcl:"ignore_extra,optional"`
	IgnoreExtraFile   string   `hcl:"ignore_extra_file,optional"`

	// RegionArgument rule options.
	IgnoreResources     []string `hcl:"ignore_resources,optional"`
	IgnoreResourcesFile string   `hcl:"ignore_resources_file,optional"`
}

// AppliesTo reports whether this check's path-scoping admits the given
// (name, typeName) target.
//
// Semantics:
//
//  1. IgnoreTargets wins unconditionally — a listed name is always
//     excluded.
//  2. When Types is non-empty, typeName must be in it.
//  3. When either Prefixes or Targets is non-empty, the name must satisfy
//     at least one: name has a listed prefix, OR name equals a listed
//     exact target. Both lists empty means "any name is fine".
//
// Intended usage: the Runner calls AppliesTo per-rule before invoking it,
// so each check can roll out independently across a large provider (the
// service-by-service migration the phase-3 design was built for).
func (c CheckConfig) AppliesTo(name, typeName string) bool {
	qualified := typeName + "/" + name

	if slices.Contains(c.IgnoreTargets, name) || slices.Contains(c.IgnoreTargets, qualified) {
		return false
	}
	for _, p := range c.IgnorePrefixes {
		if matchesQualifiedPrefix(name, typeName, p) {
			return false
		}
	}
	if len(c.Types) > 0 && !slices.Contains(c.Types, typeName) {
		return false
	}
	if len(c.Prefixes) == 0 && len(c.Targets) == 0 {
		return true
	}
	if slices.Contains(c.Targets, name) || slices.Contains(c.Targets, qualified) {
		return true
	}
	for _, p := range c.Prefixes {
		if matchesQualifiedPrefix(name, typeName, p) {
			return true
		}
	}
	return false
}

// matchesQualifiedPrefix checks if a prefix matches, supporting type/prefix
// notation. "data_source/aws_s3" matches only when typeName is "data_source"
// and name starts with "aws_s3". A plain prefix "aws_s3" matches any type.
func matchesQualifiedPrefix(name, typeName, prefix string) bool {
	if t, p, ok := strings.Cut(prefix, "/"); ok {
		return typeName == t && strings.HasPrefix(name, p)
	}
	return strings.HasPrefix(name, prefix)
}

// Load reads and parses an HCL config file. Returns a zero-value Config if
// the file doesn't exist (with default types already merged in).
//
// Relative paths in the config (provider_dir, docs_path, schema_json, and any
// *_file option) are interpreted by the OS relative to the current working
// directory at the time swissshepherd runs — the same convention as terraform,
// docker, go, make, and other tools. The location of the config file itself
// does not anchor paths; run swissshepherd from the provider repo root (or
// wherever your paths are written relative to) and point --config at the
// config file.
func Load(path string) (*Config, error) {
	if path == "" {
		path = DefaultConfigFile
	}

	if _, err := os.Stat(path); os.IsNotExist(err) {
		defaults, err := loadDefaultTypes(DocStyleReference)
		if err != nil {
			return nil, fmt.Errorf("loading embedded default types: %w", err)
		}
		return &Config{Types: defaults, DocStyle: DocStyleReference}, nil
	}

	if err := checkDuplicateChecks(path); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}

	var cfg Config
	if err := hclsimple.DecodeFile(path, nil, &cfg); err != nil {
		return nil, fmt.Errorf("parsing config %s: %w", path, err)
	}
	switch cfg.DocStyle {
	case "":
		cfg.DocStyle = DocStyleReference
	case DocStyleReference, DocStyleTfplugindocs:
	default:
		return nil, fmt.Errorf("config %s: doc_style %q must be %q or %q", path, cfg.DocStyle, DocStyleReference, DocStyleTfplugindocs)
	}

	defaults, err := loadDefaultTypes(cfg.DocStyle)
	if err != nil {
		return nil, fmt.Errorf("loading embedded default types: %w", err)
	}
	cfg.Types = mergeTypes(defaults, cfg.Types)
	for i := range cfg.Types {
		if err := cfg.Types[i].Validate(); err != nil {
			return nil, fmt.Errorf("config %s: %w", path, err)
		}
		if err := cfg.Types[i].validateSectionHeadings(cfg.Tfplugindocs()); err != nil {
			return nil, fmt.Errorf("config %s: %w", path, err)
		}
	}

	if err := cfg.resolveFiles(); err != nil {
		return nil, err
	}
	if err := cfg.validateOverrides(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if err := cfg.validateProseCasing(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if err := cfg.validateSeverity(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}
	if err := cfg.validateAllowEitherSection(); err != nil {
		return nil, fmt.Errorf("config %s: %w", path, err)
	}

	return &cfg, nil
}

// loadDefaultTypes parses the embedded default types for a doc style
// (defaults.hcl or defaults_tfplugindocs.hcl). Failures here indicate a bug
// in the embedded file — they should never fire in a shipped binary.
func loadDefaultTypes(style string) ([]Type, error) {
	name, src := "defaults.hcl", defaultsHCL
	if style == DocStyleTfplugindocs {
		name, src = "defaults_tfplugindocs.hcl", defaultsTfplugindocsHCL
	}
	var wrapper struct {
		Types []Type `hcl:"type,block"`
	}
	if err := hclsimple.Decode(name, src, nil, &wrapper); err != nil {
		return nil, err
	}
	for i := range wrapper.Types {
		if err := wrapper.Types[i].Validate(); err != nil {
			return nil, fmt.Errorf("%s: %w", name, err)
		}
	}
	return wrapper.Types, nil
}

// Override replaces schema_docs sub-check toggles for the targets it lists.
// A toggle left unset keeps the check's value. Targets are bare names, which
// match any type, or type-qualified ("resource/aws_x"), as in ignore_targets.
type Override struct {
	Targets     []string `hcl:"targets,optional"`
	TargetsFile string   `hcl:"targets_file,optional"`

	Coverage    *bool `hcl:"coverage,optional"`
	Ordering    *bool `hcl:"ordering,optional"`
	Description *bool `hcl:"description,optional"`
	Heading     *bool `hcl:"heading,optional"`
	Format      *bool `hcl:"format,optional"`
	Labels      *bool `hcl:"labels,optional"`
	Byline      *bool `hcl:"byline,optional"`
	Deprecated  *bool `hcl:"deprecated,optional"`
}

// Matches reports whether the override lists the target.
func (o Override) Matches(name, typeName string) bool {
	return slices.Contains(o.Targets, name) || slices.Contains(o.Targets, typeName+"/"+name)
}

func (o Override) setsToggle() bool {
	return slices.ContainsFunc([]*bool{o.Coverage, o.Ordering, o.Description, o.Heading, o.Format, o.Labels, o.Byline, o.Deprecated}, func(b *bool) bool { return b != nil })
}

// validateOverrides rejects override blocks that would be ignored or
// ambiguous: outside schema_docs, listing no target, setting no toggle, or
// listing a target another override also matches. Overlap is an error, not
// last-one-wins, so block order never matters.
func (c *Config) validateOverrides() error {
	for _, ch := range c.Checks {
		if len(ch.Overrides) == 0 {
			continue
		}
		if ch.Name != "schema_docs" {
			return fmt.Errorf("check %q: override blocks are only supported in check \"schema_docs\"", ch.Name)
		}
		type entry struct {
			typ, name string
			block     int
		}
		var seen []entry
		for i, o := range ch.Overrides {
			if len(o.Targets) == 0 {
				return fmt.Errorf("check %q: override %d lists no targets", ch.Name, i+1)
			}
			if !o.setsToggle() {
				return fmt.Errorf("check %q: override %d sets no sub-check", ch.Name, i+1)
			}
			for _, t := range o.Targets {
				typ, name, ok := strings.Cut(t, "/")
				if !ok {
					typ, name = "", t
				}
				for _, e := range seen {
					if e.block != i && e.name == name && (e.typ == "" || typ == "" || e.typ == typ) {
						return fmt.Errorf("check %q: target %q is matched by overrides %d and %d", ch.Name, t, e.block+1, i+1)
					}
				}
				seen = append(seen, entry{typ, name, i})
			}
		}
	}
	return nil
}

// validateProseCasing rejects an enforce_casing list this package can check
// in isolation: two entries that would match the same text (they differ
// only in case or spacing, such as "AutoScaling" and "Auto Scaling"), and
// an entry equal to its own lowercase form (which would suggest the text
// it's already written as). It cannot check enforce_casing against the
// check's built-in default list — that list lives in internal/check, which
// already imports this package, so the reverse import would cycle. The full
// merged-list validation, and the check that each word is matchable, runs
// in check.NewProseCasingRule instead.
func (c *Config) validateProseCasing() error {
	for _, ch := range c.Checks {
		if ch.Name != "prose_casing" {
			continue
		}
		seen := make(map[string]string) // match key -> normalized entry
		for _, w := range ch.EnforceCasing {
			// Normalized the same way NewProseCasingRule normalizes at
			// construction time (trimmed, inner whitespace collapsed), so a
			// config this validates as accepted can't still collide once
			// normalized — e.g. ["ARN", " Arn "] must be caught here, not
			// silently collapsed to one entry at runtime.
			w = strings.Join(strings.Fields(w), " ")
			if w == "" {
				continue
			}
			lower := strings.ToLower(w)
			if w == lower {
				return fmt.Errorf("check %q: enforce_casing entry %q is already lowercase; it would suggest itself", ch.Name, w)
			}
			key := strings.ReplaceAll(lower, " ", "")
			prev, ok := seen[key]
			switch {
			case ok && strings.EqualFold(prev, w):
				return fmt.Errorf("check %q: enforce_casing entries %q and %q differ only in case", ch.Name, prev, w)
			case ok:
				return fmt.Errorf("check %q: enforce_casing entries %q and %q differ only in case and spacing, so they match the same text; keep one", ch.Name, prev, w)
			}
			seen[key] = w
		}
	}
	return nil
}

// validateSeverity rejects a severity value that check.ParseSeverity would
// silently replace with the default (#119).
func (c *Config) validateSeverity() error {
	for _, ch := range c.Checks {
		switch strings.ToLower(strings.TrimSpace(ch.Severity)) {
		case "", "error", "warning", "warn":
		default:
			return fmt.Errorf("check %q: severity %q must be \"error\" or \"warning\"", ch.Name, ch.Severity)
		}
	}
	return nil
}

// validateAllowEitherSection rejects allow_either_section outside
// schema_docs, and an entry that would match nothing: an empty path, or a
// type qualifier that names no type.
func (c *Config) validateAllowEitherSection() error {
	for _, ch := range c.Checks {
		if len(ch.AllowEitherSection) == 0 {
			continue
		}
		if ch.Name != "schema_docs" {
			return fmt.Errorf("check %q: allow_either_section is only supported in check \"schema_docs\"", ch.Name)
		}
		for _, e := range ch.AllowEitherSection {
			t, p, qualified := strings.Cut(e, "/")
			if !qualified {
				p = t
			}
			if p == "" || strings.Contains(p, "/") {
				return fmt.Errorf("check %q: allow_either_section entry %q must be a schema path, optionally qualified by type (\"data_source/tags\")", ch.Name, e)
			}
			if qualified && c.GetType(t) == nil {
				return fmt.Errorf("check %q: allow_either_section entry %q names unknown type %q", ch.Name, e, t)
			}
		}
	}
	return nil
}

// checkDuplicateChecks rejects a config with two check blocks of the same
// name. Lookups use the first match, so a second block would be silently
// ignored (#96). Someone writing a second schema_docs block usually wants
// per-target settings, so that message points at override blocks.
func checkDuplicateChecks(path string) error {
	src, err := os.ReadFile(path)
	if err != nil {
		return fmt.Errorf("reading config: %w", err)
	}
	f, diags := hclsyntax.ParseConfig(src, path, hcl.InitialPos)
	if diags.HasErrors() {
		return nil // decoding reports syntax errors with full context
	}
	first := make(map[string]int)
	for _, b := range f.Body.(*hclsyntax.Body).Blocks {
		if b.Type != "check" || len(b.Labels) != 1 {
			continue
		}
		name, line := b.Labels[0], b.DefRange().Start.Line
		prev, ok := first[name]
		if !ok {
			first[name] = line
			continue
		}
		hint := "merge them into one block"
		if name == "schema_docs" {
			hint = "use one block with override blocks for per-target sub-check settings"
		}
		return fmt.Errorf("check %q is defined twice (lines %d and %d); %s", name, prev, line, hint)
	}
	return nil
}

// GetCheck returns the CheckConfig for a named check, or a disabled default.
func (c *Config) GetCheck(name string) CheckConfig {
	for _, ch := range c.Checks {
		if ch.Name == name {
			return ch
		}
	}
	return CheckConfig{Name: name}
}

// StyledCheck returns GetCheck(name) with the defaults of the config's doc
// style filled in where the check block leaves a setting unset. For the
// tfplugindocs style (docs/rules/doc-style.md):
//
//   - schema_docs: every field is documented in the one ## Schema section,
//     so allow_inline_read_only is always true; timeouts is a nested block
//     in that section, so skip_blocks defaults to none; every object's
//     fields have their own "Nested Schema for" heading, so
//     nested_object_attributes defaults to true; descriptions come from
//     the schema, so the description-style sub-check defaults to off; and
//     format, which checks the reference style's "* `name` - " bullets
//     line by line, defaults to off (it has never scanned ## Schema).
//   - import_section: shell code blocks are accepted, and the first block
//     needn't be a terraform import block.
func (c *Config) StyledCheck(name string) CheckConfig {
	cc := c.GetCheck(name)
	if !c.Tfplugindocs() {
		return cc
	}
	switch name {
	case "schema_docs":
		cc.AllowInlineReadOnly = new(true)
		if cc.SkipBlocks == nil {
			cc.SkipBlocks = []string{}
		}
		if cc.NestedObjectAttributes == nil {
			cc.NestedObjectAttributes = new(true)
		}
		if cc.Description == nil {
			cc.Description = new(false)
		}
		if cc.Format == nil {
			cc.Format = new(false)
		}
	case "import_section":
		if len(cc.AllowLanguages) == 0 {
			cc.AllowLanguages = []string{"terraform", "shell", "console"}
		}
		if cc.RequireImportBlock == nil {
			cc.RequireImportBlock = new(false)
		}
	}
	return cc
}

// optInChecks are off unless a check block sets enabled = true. prose_casing
// ships a non-empty default word list, so default-on would give every
// provider new findings on upgrade (docs/rules/prose-casing.md "Rollout").
var optInChecks = []string{"prose_casing"}

// IsCheckEnabled reports whether a check runs. A check block's enabled
// setting wins; without one (no block, or a block that omits enabled),
// every check is on except the opt-in checks.
func (c *Config) IsCheckEnabled(name string) bool {
	if e := c.GetCheck(name).Enabled; e != nil {
		return *e
	}
	return !slices.Contains(optInChecks, name)
}

// ShouldIgnoreContents reports whether schema+doc rules should be skipped for
// the given resource name (deprecated stubs, etc.). Entries can be bare names
// ("aws_kms_secret") matching any type, or type-qualified ("data_source/aws_kms_secret").
func (c *Config) ShouldIgnoreContents(resource, typeName string) bool {
	for _, entry := range c.IgnoreContentsCheck {
		if entry == resource || entry == typeName+"/"+resource {
			return true
		}
	}
	return false
}

// CheckBool returns a named bool option from a check block, or the given
// default when the check block doesn't exist or the field is nil.
func (c *Config) CheckBool(checkName, field string, defaultVal bool) bool {
	for _, ch := range c.Checks {
		if ch.Name != checkName {
			continue
		}
		switch field {
		case "require_identity_section":
			if ch.RequireIdentitySection != nil {
				return *ch.RequireIdentitySection
			}
		}
	}
	return defaultVal
}

// ProviderName extracts the short provider name from the source.
func (c *Config) ProviderName() string {
	parts := strings.Split(c.ProviderSource, "/")
	if len(parts) > 0 {
		return parts[len(parts)-1]
	}
	return ""
}

// FileMatchIgnoreMissing returns the ignore_missing list from the file_match
// check block. Used by the Runner to suppress "doc not found" log warnings.
func (c *Config) FileMatchIgnoreMissing() []string {
	return c.GetCheck("file_match").IgnoreMissing
}

// resolveFiles loads any _file references into their corresponding slice fields.
func (c *Config) resolveFiles() error {
	for i := range c.Checks {
		ch := &c.Checks[i]
		if ch.IgnoreTargetsFile != "" {
			lines, err := readLines(ch.IgnoreTargetsFile)
			if err != nil {
				return err
			}
			ch.IgnoreTargets = append(ch.IgnoreTargets, lines...)
		}
		for j := range ch.Overrides {
			o := &ch.Overrides[j]
			if o.TargetsFile == "" {
				continue
			}
			lines, err := readLines(o.TargetsFile)
			if err != nil {
				return err
			}
			o.Targets = append(o.Targets, lines...)
		}
		if ch.SkipBlocksFile != "" {
			lines, err := readLines(ch.SkipBlocksFile)
			if err != nil {
				return err
			}
			// Non-nil even when the file lists nothing: a nil SkipBlocks
			// means "use the default".
			ch.SkipBlocks = append(ch.SkipBlocks, lines...)
			if ch.SkipBlocks == nil {
				ch.SkipBlocks = []string{}
			}
		}
		if ch.AllowSubcategoriesFile != "" {
			lines, err := readLines(ch.AllowSubcategoriesFile)
			if err != nil {
				return err
			}
			ch.AllowSubcategories = append(ch.AllowSubcategories, lines...)
		}
	}

	if c.IgnoreContentsCheckFile != "" {
		lines, err := readLines(c.IgnoreContentsCheckFile)
		if err != nil {
			return err
		}
		c.IgnoreContentsCheck = append(c.IgnoreContentsCheck, lines...)
	}

	for i := range c.Checks {
		ch := &c.Checks[i]
		if ch.IgnoreResourcesFile != "" {
			lines, err := readLines(ch.IgnoreResourcesFile)
			if err != nil {
				return err
			}
			ch.IgnoreResources = append(ch.IgnoreResources, lines...)
		}
		if ch.IgnoreMissingFile != "" {
			lines, err := readLines(ch.IgnoreMissingFile)
			if err != nil {
				return err
			}
			ch.IgnoreMissing = append(ch.IgnoreMissing, lines...)
		}
		if ch.IgnoreExtraFile != "" {
			lines, err := readLines(ch.IgnoreExtraFile)
			if err != nil {
				return err
			}
			ch.IgnoreExtra = append(ch.IgnoreExtra, lines...)
		}
	}

	return nil
}

// readLines reads a file and returns non-empty, trimmed lines.
func readLines(path string) ([]string, error) {
	f, err := os.Open(path)
	if err != nil {
		return nil, fmt.Errorf("reading list file %s: %w", path, err)
	}
	defer f.Close()

	var lines []string
	scanner := bufio.NewScanner(f)
	for scanner.Scan() {
		line := strings.TrimSpace(scanner.Text())
		if line != "" && !strings.HasPrefix(line, "#") {
			lines = append(lines, line)
		}
	}
	return lines, scanner.Err()
}
