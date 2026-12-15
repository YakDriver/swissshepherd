// Copyright IBM Corp. 2019, 2026
// SPDX-License-Identifier: MPL-2.0

package doc

import (
	"bytes"
	"fmt"
	"html"
	"maps"
	"net/url"
	"os"
	"slices"
	"strings"
	"unicode"

	"github.com/yuin/goldmark"
	"github.com/yuin/goldmark/ast"
	"github.com/yuin/goldmark/text"
	"github.com/yuin/goldmark/util"
	"gopkg.in/yaml.v3"
)

// DocAttribute represents a single documented attribute.
type DocAttribute struct {
	Name        string
	Required    bool
	Optional    bool
	ReadOnly    bool
	Deprecated  bool
	Description string
	Line        int    // 1-based line number in the source file
	LinkAnchor  string // target of a `[text](#anchor)` link in the item, without the leading '#'
}

// MalformedAttr records an attribute name with a formatting issue and its location.
type MalformedAttr struct {
	Name string
	Line int
}

// LinkRef records an in-page Markdown link (destination beginning with "#")
// found anywhere in the document, with the fragment (sans "#") and the 1-based
// source line of the block that contains it.
type LinkRef struct {
	Fragment string
	Line     int
}

// DocBlock represents a documented block section.
type DocBlock struct {
	Name                string
	Heading             string
	HeadingLine         int // 1-based source line of the block's heading (0 if none)
	Attributes          []DocAttribute
	MalformedAttributes []MalformedAttr // attributes found but with formatting issues
	SplitByLabel        bool            // true if the doc explicitly separates required/optional with distinct bylines
	// SpansSubsections is true when the entry represents more than one physical
	// subsection: it accumulated attributes or malformed bullets from a dot-path
	// reference at an earlier location before its heading, or a later heading
	// normalized to the same block key. A single "move this subsection" cannot
	// relocate all of it, so the misplacement rule must not collapse such an
	// entry (it emits per-attribute moves instead).
	SpansSubsections bool
	// Occurrences lists each heading that normalized to this block's key, in
	// document order, with the bullets written under it. Attributes is their
	// merged union plus any content routed here from elsewhere on the page.
	// With two or more occurrences a reader can't tell which block each
	// heading documents, so coverage judges them one by one
	// (docs/rules/coverage-path-resolution.md §5).
	Occurrences []Occurrence
}

// Occurrence is one heading that normalized to a block key, with its bullets.
type Occurrence struct {
	Heading    string
	Line       int
	Attributes []DocAttribute
}

// HeadingTemplates defines patterns for recognizing block headings.
// Use {Block} for a snake_case block name placeholder.
// Use {Title} for a title-case name placeholder (converted to snake_case).
type HeadingTemplates []string

// Render produces a heading string from a template and block name.
// For {Block} templates, inserts the name directly.
// For {Path} templates, inserts the dot-notation path directly (the
// caller is expected to pass a path-shaped name).
// For {Title} templates, converts snake_case to Title Case.
// {Parent} is left as-is (caller must substitute if needed).
func RenderHeading(tmpl, blockName string) string {
	result := strings.Replace(tmpl, "{Block}", blockName, 1)
	result = strings.Replace(result, "{Path}", blockName, 1)
	result = strings.Replace(result, "{Title}", snakeToTitle(blockName), 1)
	return result
}

// isSnakeCaseSegment reports whether s is a non-empty run of [a-z0-9_].
// Used to validate {Path} segments so headings like `foo-bar` or `a/b`
// don't slip through the dot-notation matcher.
func isSnakeCaseSegment(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c >= 'a' && c <= 'z':
		case c >= '0' && c <= '9':
		case c == '_':
		default:
			return false
		}
	}
	return true
}

func snakeToTitle(s string) string {
	words := strings.Split(s, "_")
	for i, w := range words {
		if w != "" {
			words[i] = strings.ToUpper(w[:1]) + w[1:]
		}
	}
	return strings.Join(words, " ")
}

// DefaultHeadingTemplates accepts common formats, including the
// tfplugindocs "Nested Schema for `<path>`" form and the dot-notation
// `<path>` Block / `<path>` forms that disambiguate blocks whose leaf
// names repeat under multiple parents.
func DefaultHeadingTemplates() HeadingTemplates {
	return HeadingTemplates{
		"`{Path}` Block",
		"`{Block}` Block",
		"{Block} Block",
		"Nested Schema for `{Path}`",
		"`{Path}`",
		"`{Block}`",
		"{Block}",
		"{Title}",
	}
}

// Match tries each template against a heading and returns the extracted block name, or "".
func (t HeadingTemplates) Match(heading string) string {
	names := t.MatchAll(heading)
	if len(names) > 0 {
		return names[0]
	}
	return ""
}

// HeadingLine is one heading found by HeadingLines.
type HeadingLine struct {
	Level int
	Text  string
}

// HeadingLines returns every heading in source keyed by the 1-based line its
// text is on, parsed the way ParseWithOptions parses (frontmatter blanked
// first), so ATX and Setext headings, indentation, and fences agree with the
// parser's own block resolution. A Setext heading is keyed by its text line,
// not its underline. An empty ATX heading ("##") has no text line and is
// omitted.
func HeadingLines(source []byte) map[int]HeadingLine {
	parseSource := stripFrontmatter(source)
	tree := goldmark.New().Parser().Parse(text.NewReader(parseSource))
	idx := newLineIndex(parseSource)
	out := make(map[int]HeadingLine)
	_ = ast.Walk(tree, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		h, ok := node.(*ast.Heading)
		if !entering || !ok {
			return ast.WalkContinue, nil
		}
		if line := nodeLineNumber(h, idx); line > 0 {
			out[line] = HeadingLine{Level: h.Level, Text: string(h.Text(parseSource))}
		}
		return ast.WalkSkipChildren, nil
	})
	return out
}

// HeadingText parses a single Markdown heading line and returns the same
// text Goldmark hands HeadingTemplates.Match during a full document parse:
// inline markup (emphasis, code spans, link text) resolved to plain text,
// with the leading "#" markers and surrounding whitespace already removed.
// A caller that strips "#" itself and calls Match on the raw remainder
// diverges from the parser the moment the heading contains inline markup —
// "### *tls* Block" parses to block name "tls", but naive "#"-stripping
// leaves the asterisks in and fails to match at all.
func HeadingText(line string) string {
	reader := text.NewReader([]byte(line))
	tree := goldmark.New().Parser().Parse(reader)
	var result string
	_ = ast.Walk(tree, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if h, ok := node.(*ast.Heading); ok {
			result = string(h.Text([]byte(line)))
			return ast.WalkStop, nil
		}
		return ast.WalkContinue, nil
	})
	return result
}

// MatchAll returns all block names from a heading. Combined headings like
// "`publish_auth_mode` and `subscribe_auth_mode`" return both names.
//
// MatchAll is only meaningful for headings that the doc structure permits
// in the Argument Reference or Attribute Reference sections. The parser
// guards the call site so it never sees Example Usage subheadings.
func (t HeadingTemplates) MatchAll(heading string) []string {
	h := strings.TrimSpace(heading)

	// Try combined "X and Y" pattern first.
	if parts := splitCombinedHeading(h); len(parts) > 1 {
		var names []string
		for _, part := range parts {
			for _, tmpl := range t {
				if name := matchTemplate(tmpl, part); name != "" {
					names = append(names, name)
					break
				}
			}
		}
		if len(names) == len(parts) {
			return names
		}
	}

	for _, tmpl := range t {
		if name := matchTemplate(tmpl, h); name != "" {
			return []string{name}
		}
	}
	return nil
}

// splitCombinedHeading splits headings like "X and Y" or "X, Y, and Z" into parts.
func splitCombinedHeading(heading string) []string {
	if !strings.Contains(heading, " and ") {
		return nil
	}
	var result []string
	for p := range strings.SplitSeq(heading, " and ") {
		p = strings.TrimSpace(p)
		if strings.Contains(p, ", ") || strings.HasSuffix(p, ",") {
			for sub := range strings.SplitSeq(p, ", ") {
				sub = strings.TrimRight(strings.TrimSpace(sub), ",")
				if sub != "" {
					result = append(result, sub)
				}
			}
		} else if p != "" {
			result = append(result, p)
		}
	}
	if len(result) < 2 {
		return nil
	}
	return result
}

// matchTemplate tries to match a single template against a heading.
func matchTemplate(tmpl, heading string) string {
	// {Block} matches a snake_case name (no spaces, lowercase with underscores)
	// {Path}  matches a dot-separated chain of snake_case segments (e.g.
	//         "partition_spec.fields", "analyzer_configuration.internal_access_configuration").
	//         This is the tfplugindocs-compatible form and also the
	//         unambiguous AWS-provider form for blocks whose leaf name
	//         repeats under multiple parents. The returned key is the
	//         literal dot-notation path, so the check package's section
	//         resolver matches it by full path directly.
	// {Title} matches title-case words (converted to snake_case)
	// {Parent} matches a snake_case name (used as disambiguator, value is discarded)

	// Handle {Parent} by replacing it with a greedy snake_case match.
	if strings.Contains(tmpl, "{Parent}") {
		// Strip backticks from template, split on {Parent}
		clean := strings.ReplaceAll(tmpl, "`", "")
		before, after, _ := strings.Cut(clean, "{Parent}")
		before = strings.TrimSpace(before)

		if before != "" && !strings.HasPrefix(heading, before) {
			return ""
		}
		rest := heading[len(before):]
		rest = strings.TrimSpace(rest)

		// The after portion contains {Block} and possibly a suffix like "Block".
		// Extract the suffix after {Block}.
		afterClean := strings.TrimSpace(strings.ReplaceAll(after, "`", ""))
		_, blockSuffix, _ := strings.Cut(afterClean, "{Block}")
		blockSuffix = strings.TrimSpace(blockSuffix)

		// Strip the suffix from the heading remainder to isolate "parent... block_name"
		candidate := rest
		if blockSuffix != "" {
			if !strings.HasSuffix(candidate, blockSuffix) {
				return ""
			}
			candidate = strings.TrimSuffix(candidate, blockSuffix)
			candidate = strings.TrimSpace(candidate)
		}

		// The last word is the block name; everything before is the parent.
		lastSpace := strings.LastIndexByte(candidate, ' ')
		if lastSpace < 0 {
			return ""
		}
		parent := candidate[:lastSpace]
		blockName := candidate[lastSpace+1:]

		// Validate: parent must be all lowercase words, block must be snake_case
		if parent == "" || blockName == "" {
			return ""
		}
		if blockName != strings.ToLower(blockName) || strings.Contains(blockName, " ") {
			return ""
		}
		for word := range strings.FieldsSeq(parent) {
			if word != strings.ToLower(word) {
				return ""
			}
		}

		// Return composite key with enough parent context to disambiguate
		// For "a b c block_name", prefer "b.c.block_name" if multiple parents exist
		// to handle cases like "dest s3 format config" vs "dest upsolver format config"
		parentWords := strings.Fields(parent)
		if len(parentWords) >= 2 {
			// Use last two parent words for disambiguation
			return parentWords[len(parentWords)-2] + "." + parentWords[len(parentWords)-1] + "." + blockName
		}
		// Single parent: use it directly
		return parentWords[0] + "." + blockName
	}

	if strings.Contains(tmpl, "{Path}") {
		prefix, suffix, _ := strings.Cut(tmpl, "{Path}")
		// Goldmark strips backticks from inline code spans, so a template
		// like "`{Path}` Block" arrives as "{Path} Block". Mirror that
		// here for parity with the {Block} branch.
		prefix = strings.ReplaceAll(prefix, "`", "")
		suffix = strings.ReplaceAll(suffix, "`", "")

		if !strings.HasPrefix(heading, prefix) || !strings.HasSuffix(heading, suffix) {
			return ""
		}
		path := heading[len(prefix) : len(heading)-len(suffix)]
		path = strings.TrimSpace(path)
		if path == "" {
			return ""
		}
		// Must be one or more dot-separated lowercase snake_case segments.
		// Each segment is [a-z0-9_]+. Reject leading/trailing/double dots
		// and any non-snake content (hyphens, slashes, uppercase, etc.).
		if strings.HasPrefix(path, ".") || strings.HasSuffix(path, ".") {
			return ""
		}
		for seg := range strings.SplitSeq(path, ".") {
			if seg == "" {
				return ""
			}
			if !isSnakeCaseSegment(seg) {
				return ""
			}
		}
		return path
	}

	if strings.Contains(tmpl, "{Block}") {
		prefix, suffix, _ := strings.Cut(tmpl, "{Block}")
		// Goldmark strips backticks from inline code, so "`{Block}` Block" becomes "{Block} Block" in practice
		prefix = strings.ReplaceAll(prefix, "`", "")
		suffix = strings.ReplaceAll(suffix, "`", "")

		if !strings.HasPrefix(heading, prefix) || !strings.HasSuffix(heading, suffix) {
			return ""
		}
		name := heading[len(prefix) : len(heading)-len(suffix)]
		name = strings.TrimSpace(name)
		// Must be a real snake_case segment: [a-z0-9_]+, no spaces,
		// no hyphens/slashes/punctuation. Mirrors the {Path}
		// validation so a typo like "foo-bar Block" doesn't slip
		// through and produce a doc block keyed by an invalid name.
		if !isSnakeCaseSegment(name) {
			return ""
		}
		return name
	}

	if strings.Contains(tmpl, "{Title}") {
		prefix, suffix, _ := strings.Cut(tmpl, "{Title}")
		prefix = strings.ReplaceAll(prefix, "`", "")
		suffix = strings.ReplaceAll(suffix, "`", "")

		if !strings.HasPrefix(heading, prefix) || !strings.HasSuffix(heading, suffix) {
			return ""
		}
		title := heading[len(prefix) : len(heading)-len(suffix)]
		title = strings.TrimSpace(title)
		if title == "" {
			return ""
		}
		// Must start with uppercase (title case) to distinguish from bare snake_case
		if title[0] < 'A' || title[0] > 'Z' {
			return ""
		}
		return titleToSnake(title)
	}

	return ""
}

// Orphan is an unparseable heading whose bullets belong to no section
// (docs/rules/coverage-path-resolution.md §5).
type Orphan struct {
	Line         int
	Text         string
	InAttributes bool           // in Attribute Reference rather than Argument Reference
	Bullets      []DocAttribute // bullets under the heading, checked only for block-independent style
}

// ProseLeadIn is a paragraph that may introduce a list for a block other than
// the section it sits in.
type ProseLeadIn struct {
	Line         int
	Text         string
	InAttributes bool
	Section      string         // key of the section the following bullets are credited to
	Bullets      []DocAttribute // the following list's bullets
	// AfterHeading is set when no list has been read since the section's
	// heading, so the prose may instead introduce the section's own list.
	AfterHeading bool
	// Orphaned is set under an unparseable heading: the bullets are credited
	// to no section, and Section is meaningless.
	Orphaned bool
	// Nested holds the bullets' inline-indented sub-bullets when
	// CaptureNestedAttributes is on, keyed by dot-path relative to the
	// section ("settings", "settings.level"). Unless Orphaned, they're also
	// captured under Section, where the parser can't know they belong to
	// the block the prose names.
	Nested map[string][]DocAttribute
}

// Document represents a parsed documentation file.
type Document struct {
	ResourceName    string
	ArgumentBlocks  map[string]*DocBlock
	AttributeBlocks map[string]*DocBlock
	Sections        *Sections
	// BlockAnchors maps a subsection heading's GitHub anchor slug to the
	// primary block name it defines, so a bullet that links to a shared
	// subsection (`management` - ... See [Endpoint](#endpoint)) can be
	// resolved to that subsection's documented attributes.
	BlockAnchors map[string]string
	// HeadingAnchors is the set of GitHub anchor slugs generated by every
	// heading in the document, including the numeric suffixes GitHub appends
	// to duplicate slugs (e.g. "grpc-block", "grpc-block-1"). Used to verify
	// that in-page links (`](#anchor)`) resolve to a real heading.
	HeadingAnchors map[string]bool
	// HTMLAnchors is the set of id and name values on <a> elements in raw
	// HTML outside code and comments, such as the <a id="nestedblock--part">
	// that tfplugindocs writes above each nested schema heading. A link to
	// one resolves like a link to a heading (#120). Kept apart from
	// HeadingAnchors because they take no part in GitHub's duplicate-slug
	// suffixing.
	HTMLAnchors map[string]bool
	// Orphans records H3+ headings in Argument or Attribute Reference that
	// match no heading template. Their bullets belong to no section.
	Orphans []Orphan
	// ProseLeadIns records colon-terminated paragraphs that name something in
	// backticks and introduce a further list after a section's own bullets,
	// with that list's bullet names. The bullets stay in the section: whether
	// the prose introduces a different block can only be judged against the
	// schema.
	ProseLeadIns []ProseLeadIn
	// InPageLinks lists every in-page link (destination beginning with "#")
	// found anywhere in the document, used to validate that link fragments
	// resolve to an existing heading anchor.
	InPageLinks []LinkRef
	source      []byte
}

// Source returns the raw markdown source bytes.
func (d *Document) Source() []byte { return d.source }

// ParseFile reads and parses a markdown documentation file (accepts all heading styles).
func ParseFile(path string) (*Document, error) {
	return ParseFileWithTemplates(path, DefaultHeadingTemplates())
}

// ParseFileWithTemplates reads and parses with specific heading templates.
func ParseFileWithTemplates(path string, templates HeadingTemplates) (*Document, error) {
	source, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("reading doc file: %w", err)
	}
	return ParseWithTemplates(source, path, templates)
}

// Parse parses markdown source (accepts all heading styles).
func Parse(source []byte, name string) (*Document, error) {
	return ParseWithTemplates(source, name, DefaultHeadingTemplates())
}

// ParseWithTemplates parses markdown source with specific heading templates.
func ParseWithTemplates(source []byte, name string, templates HeadingTemplates) (*Document, error) {
	return ParseWithOptions(source, name, templates, ParseOptions{})
}

// ParseOptions controls optional parsing behavior.
type ParseOptions struct {
	// CaptureNestedAttributes, when true, records inline-indented nested
	// list attributes (the "Each object has the following attributes:"
	// pattern used to document list(object({...})) fields) as dot-path
	// keyed DocBlocks, e.g. an "items" bullet with indented "arn"/"dns_entry"
	// sub-bullets yields blocks "items" and "items.dns_entry". Off by
	// default: nested sub-bullets are ignored, exactly as before.
	CaptureNestedAttributes bool

	// ArgumentsHeading and AttributesHeading are the level-2 heading texts
	// of the arguments and attributes sections (Type.ArgumentsHeading and
	// Type.AttributesHeading). An exact match always counts. Unless
	// Tfplugindocs is set, so does the legacy prefix rule: a heading
	// beginning with "Argument" or "Attribute".
	ArgumentsHeading  string
	AttributesHeading string

	// Tfplugindocs reads the arguments section the way terraform-plugin-docs
	// writes it (doc_style = "tfplugindocs"): every field in one section,
	// grouped under "### Required", "### Optional", and "### Read-Only"
	// headings at the root and "Required:" / "Optional:" / "Read-Only:"
	// paragraphs under each "### Nested Schema for `path`" heading. A
	// bullet's label comes from its group, and the bullet itself is
	// "- `name` (Type, Deprecated) Description" (older releases bold the
	// name instead). See docs/rules/doc-style.md.
	Tfplugindocs bool
}

// ParseWithOptions parses markdown source with specific heading templates and
// optional parsing behavior.
func ParseWithOptions(source []byte, name string, templates HeadingTemplates, opts ParseOptions) (*Document, error) {
	// Strip YAML frontmatter before handing the source to Goldmark.
	// Goldmark without the meta extension treats the closing "---" as a
	// setext H2 underline for the preceding paragraph, which produces
	// spurious section headings. Blank out the frontmatter region in place
	// so byte offsets and line numbers remain accurate for the rest of
	// the file.
	parseSource := stripFrontmatter(source)
	md := goldmark.New()
	reader := text.NewReader(parseSource)
	tree := md.Parser().Parse(reader)

	doc := &Document{
		ResourceName:    name,
		ArgumentBlocks:  make(map[string]*DocBlock),
		AttributeBlocks: make(map[string]*DocBlock),
		Sections:        &Sections{},
		source:          source,
	}

	idx := newLineIndex(source)
	extractBlocks(tree, source, idx, doc, templates, opts)
	doc.HeadingAnchors = dedupAnchorSet(collectHeadingSlugs(tree, source))
	doc.HTMLAnchors = collectHTMLAnchors(tree, source)
	doc.InPageLinks = collectInPageLinks(tree, idx)
	return doc, nil
}

// collectHTMLAnchors returns the id and name values of <a> elements in the
// document's raw HTML: HTML blocks and inline raw HTML. Goldmark never parses
// HTML inside code spans or fenced code as either, so those are excluded
// without extra work.
func collectHTMLAnchors(tree ast.Node, source []byte) map[string]bool {
	set := make(map[string]bool)
	_ = ast.Walk(tree, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		var raw []byte
		switch t := n.(type) {
		case *ast.HTMLBlock:
			lines := t.Lines()
			for i := range lines.Len() {
				seg := lines.At(i)
				raw = append(raw, seg.Value(source)...)
			}
			if t.HasClosure() {
				raw = append(raw, t.ClosureLine.Value(source)...)
			}
		case *ast.RawHTML:
			for i := range t.Segments.Len() {
				seg := t.Segments.At(i)
				raw = append(raw, seg.Value(source)...)
			}
		default:
			return ast.WalkContinue, nil
		}
		addHTMLAnchors(string(raw), set)
		return ast.WalkContinue, nil
	})
	return set
}

// addHTMLAnchors adds to set the id and name values of every <a> start tag in
// the HTML fragment s, entity-decoded as a browser reads them. It skips
// comments and reads every start tag's attributes the way an HTML tokenizer
// does, with quote-aware boundaries, so text inside a quoted value (an "id=",
// a ">", or a whole "<a id=...>") is never taken for markup.
func addHTMLAnchors(s string, set map[string]bool) {
	for {
		i := strings.IndexByte(s, '<')
		if i < 0 {
			return
		}
		s = s[i+1:]
		if rest, ok := strings.CutPrefix(s, "!--"); ok {
			_, after, found := strings.Cut(rest, "-->")
			if !found {
				return
			}
			s = after
			continue
		}
		n := strings.IndexFunc(s, func(r rune) bool { return isHTMLSpace(r) || r == '/' || r == '>' })
		if n < 0 {
			n = len(s)
		}
		if n == 0 || !isASCIILetter(s[0]) {
			continue
		}
		s = addTagAnchors(s[n:], strings.EqualFold(s[:n], "a"), set)
	}
}

// addTagAnchors reads the attributes of a start tag whose name has been
// consumed and returns the input after the tag's closing ">" ("" if the tag
// is unterminated). For an <a> tag (isAnchor), it adds the id and name
// values to set.
func addTagAnchors(s string, isAnchor bool, set map[string]bool) string {
	for {
		s = strings.TrimLeftFunc(s, func(r rune) bool { return isHTMLSpace(r) || r == '/' })
		if s == "" {
			return ""
		}
		if s[0] == '>' {
			return s[1:]
		}
		// An attribute name runs to whitespace, "/", ">", or "=", but a
		// leading "=" belongs to the name, so every pass consumes input.
		n := 1 + strings.IndexFunc(s[1:], func(r rune) bool {
			return isHTMLSpace(r) || r == '/' || r == '>' || r == '='
		})
		if n == 0 {
			n = len(s)
		}
		name := s[:n]
		s = strings.TrimLeftFunc(s[n:], isHTMLSpace)
		rest, ok := strings.CutPrefix(s, "=")
		if !ok {
			continue
		}
		s = strings.TrimLeftFunc(rest, isHTMLSpace)
		var value string
		switch {
		case s == "":
			return ""
		case s[0] == '"' || s[0] == '\'':
			v, after, found := strings.Cut(s[1:], s[:1])
			if !found {
				return ""
			}
			value, s = v, after
		default:
			end := strings.IndexFunc(s, func(r rune) bool { return isHTMLSpace(r) || r == '>' })
			if end < 0 {
				end = len(s)
			}
			value, s = s[:end], s[end:]
		}
		if isAnchor && value != "" && (strings.EqualFold(name, "id") || strings.EqualFold(name, "name")) {
			set[html.UnescapeString(value)] = true
		}
	}
}

func isHTMLSpace(r rune) bool {
	return r == ' ' || r == '\t' || r == '\n' || r == '\r' || r == '\f'
}

func isASCIILetter(c byte) bool {
	return c >= 'a' && c <= 'z' || c >= 'A' && c <= 'Z'
}

// collectHeadingSlugs walks the whole AST and returns the GitHub anchor slug of
// every heading, in document order. It is a full-tree pass (not folded into
// extractBlocks, which skips list subtrees) so a heading nested inside a list
// item — whose anchor GitHub still generates — is included; otherwise a valid
// link to it would be reported as a dead anchor.
func collectHeadingSlugs(tree ast.Node, source []byte) []string {
	var slugs []string
	_ = ast.Walk(tree, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if h, ok := n.(*ast.Heading); ok {
			slugs = append(slugs, headingAnchorSlug(headingSlugText(h, source)))
		}
		return ast.WalkContinue, nil
	})
	return slugs
}

// headingSlugText returns a heading's visible text as GitHub sees it when
// generating an anchor id, which differs from goldmark's Node.Text: Node.Text
// returns raw source segments, so HTML entity spellings ("&amp;") and inline
// raw-HTML tag bytes ("<em>") would leak into the slug and make a link to the
// rendered anchor look dead. This walk instead excludes raw-HTML tag nodes,
// decodes entities and Markdown backslash escapes in ordinary text (in
// goldmark's rendered-href order), and keeps code-span content verbatim —
// Markdown does not decode escapes or entities inside code spans, and their
// text is visible in the heading (e.g. "`ec2_configuration` Block").
func headingSlugText(h *ast.Heading, source []byte) string {
	var b bytes.Buffer
	var walk func(n ast.Node)
	walk = func(n ast.Node) {
		for c := n.FirstChild(); c != nil; c = c.NextSibling() {
			switch t := c.(type) {
			case *ast.RawHTML:
				// Inline HTML tags contribute no text to the rendered
				// heading; any text between tags is separate Text nodes.
			case *ast.AutoLink:
				// An autolink's label is rendered as visible heading text,
				// but goldmark keeps it in an unexported field rather than a
				// child node, so it is invisible to the default walk below.
				b.Write(t.Label(source))
			case *ast.CodeSpan:
				b.Write(t.Text(source))
			case *ast.Text:
				b.Write(decodeGoldmarkText(t.Value(source)))
				if t.SoftLineBreak() {
					b.WriteByte('\n')
				}
			case *ast.String:
				b.Write(t.Value)
			default:
				walk(c)
			}
		}
	}
	walk(h)
	return b.String()
}

// decodeGoldmarkText resolves Markdown backslash escapes, numeric references,
// and named HTML entities in the exact order goldmark's renderer applies them
// (UnescapePunctuations, ResolveNumericReferences, ResolveEntityNames), turning
// raw source text into the characters a browser actually renders.
func decodeGoldmarkText(raw []byte) []byte {
	b := util.UnescapePunctuations(raw)
	b = util.ResolveNumericReferences(b)
	return util.ResolveEntityNames(b)
}

// collectInPageLinks walks the parsed AST and returns every in-page link (a
// Markdown link whose destination begins with "#"), recording the fragment
// (sans "#") and the source line of the block that contains it. Walking the
// AST — rather than scanning raw text — captures links in any section (prose,
// bullets, callouts) while naturally excluding links inside code spans and
// fenced code blocks, which Goldmark does not parse as links. Inline nodes
// carry no line information, so the most recently seen block's line is used.
func collectInPageLinks(tree ast.Node, idx *lineIndex) []LinkRef {
	var links []LinkRef
	currentLine := 0
	_ = ast.Walk(tree, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}
		if n.Type() == ast.TypeBlock {
			if ln := nodeLineNumber(n, idx); ln > 0 {
				currentLine = ln
			}
		}
		if link, ok := n.(*ast.Link); ok {
			if frag, ok := inPageFragment(link.Destination); ok {
				links = append(links, LinkRef{
					Fragment: frag,
					Line:     currentLine,
				})
			}
		}
		return ast.WalkContinue, nil
	})
	return links
}

// inPageFragment reports whether a Markdown link destination renders as an
// in-page anchor (its href begins with "#") and, if so, returns the resolved
// fragment. Goldmark stores the destination verbatim, so Markdown backslash
// escapes ("\#foo"), HTML entities ("&#35;foo", "foo&amp;bar"), and
// percent-encoding ("%C3%BCber") are all still present. The destination is
// first decoded the way goldmark's renderer produces the href —
// util.URLEscape(dest, true) applies UnescapePunctuations, then
// ResolveNumericReferences, then ResolveEntityNames — so an escaped or
// entity-encoded "#" opener is recognized as an in-page link rather than
// skipped. Order matters: resolving named entities before numeric references
// would recursively decode a fragment such as "x&amp;#95;y" to "x_y", whereas
// goldmark renders the literal "x&#95;y", so the wrong order can accept a dead
// link. Only after the leading-"#" test is the fragment percent-decoded, so a
// percent-encoded "#" ("%23foo") stays a non-fragment path and is correctly
// ignored. On a malformed percent-escape the (entity/escape-normalized)
// fragment is kept so a genuinely broken link is still reported rather than
// silently dropped.
func inPageFragment(dest []byte) (string, bool) {
	decoded := string(decodeGoldmarkText(dest))
	frag, ok := strings.CutPrefix(decoded, "#")
	if !ok {
		return "", false
	}
	if unescaped, err := url.PathUnescape(frag); err == nil {
		frag = unescaped
	}
	return frag, true
}

// stripFrontmatter returns a copy of source where any leading YAML
// frontmatter block (delimited by "---" on its own line at the start, and a
// matching "---" line that follows) is replaced byte-for-byte with spaces,
// preserving newlines. Goldmark therefore sees blank lines where the
// frontmatter was, while every byte offset and line number in the
// remaining content stays identical to the original.
//
// The candidate region between opener and closer is validated as YAML
// before stripping. This prevents two failure modes:
//
//  1. A body thematic break ("\n---\n" further down in real content) being
//     mistaken for the frontmatter closer when the file's frontmatter is
//     malformed (no proper closer).
//  2. A "\n---" without a trailing newline being matched anywhere in the
//     body and silently truncating real content.
//
// When uncertain, the source is returned unchanged. Goldmark will then
// produce a setext H2 heading for the malformed closer, which the
// section_presence rule reports as a stray unknown section — annoying but
// non-destructive.
func stripFrontmatter(source []byte) []byte {
	// Detect opener: "---\n" or "---\r\n" at the very start.
	openerLen := 0
	switch {
	case bytes.HasPrefix(source, []byte("---\n")):
		openerLen = 4
	case bytes.HasPrefix(source, []byte("---\r\n")):
		openerLen = 5
	default:
		return source
	}

	rest := source[openerLen:]

	// Try each closer pattern in turn. The first two are anchored to a
	// trailing newline (LF or CRLF); the last two are EOF-only and require
	// the match to land at the end of the source.
	type candidate struct {
		// blockEnd is the absolute offset (relative to source) where the
		// frontmatter region ends — i.e., the byte after the closing
		// "---" line.
		blockEnd int
		// blockStart and blockStop bound the YAML body to validate.
		blockStart int
		blockStop  int
	}

	var candidates []candidate

	for _, sep := range [][]byte{
		[]byte("\n---\n"),
		[]byte("\n---\r\n"),
	} {
		if idx := bytes.Index(rest, sep); idx >= 0 {
			candidates = append(candidates, candidate{
				blockStart: openerLen,
				blockStop:  openerLen + idx, // up to the "\n" before "---"
				blockEnd:   openerLen + idx + len(sep),
			})
		}
	}
	for _, suffix := range [][]byte{
		[]byte("\n---\r"),
		[]byte("\n---"),
	} {
		if bytes.HasSuffix(rest, suffix) {
			candidates = append(candidates, candidate{
				blockStart: openerLen,
				blockStop:  len(source) - len(suffix),
				blockEnd:   len(source),
			})
		}
	}

	// Try each candidate in order. The first whose YAML region parses
	// cleanly wins. If none parse, leave source untouched.
	for _, c := range candidates {
		body := source[c.blockStart:c.blockStop]
		var stub map[string]any
		if err := yaml.Unmarshal(body, &stub); err == nil {
			return blankFrontmatter(source, c.blockEnd)
		}
	}
	return source
}

// blankFrontmatter returns a copy of source with bytes [0, end) replaced
// by spaces, preserving '\n' and '\r' so byte offsets and line numbers
// stay aligned with the original.
func blankFrontmatter(source []byte, end int) []byte {
	out := make([]byte, len(source))
	copy(out, source)
	for i := range end {
		if out[i] != '\n' && out[i] != '\r' {
			out[i] = ' '
		}
	}
	return out
}

func extractBlocks(tree ast.Node, source []byte, idx *lineIndex, doc *Document, templates HeadingTemplates, opts ParseOptions) {
	captureNested := opts.CaptureNestedAttributes
	// group is the tfplugindocs group ("Required", "Optional", or
	// "Read-Only") the next bullets belong to (ParseOptions.Tfplugindocs).
	var group string
	var currentBlockName string
	var currentBlockAliases []string
	// orphaned is set by an H3+ heading in Argument or Attribute Reference that
	// matches no heading template. Bullets under it belong to no section: they
	// must not be credited to whatever section came before
	// (docs/rules/coverage-path-resolution.md §5).
	var orphaned bool
	// listSinceHeading is set once a bullet list has been read since the last
	// heading. A colon-terminated paragraph that names a different block may
	// introduce bullets for that block rather than the current section; before
	// any list it may instead introduce the section's own (AfterHeading).
	var listSinceHeading bool
	// activeProse is the index in doc.ProseLeadIns whose lists come next, or
	// -1. Like a heading, a prose lead-in is in effect until the next heading
	// or lead-in, so a code block interrupting its list doesn't end it.
	activeProse := -1
	// orphanIdx is the index in doc.Orphans of the heading now in effect, or -1.
	orphanIdx := -1
	// underHeading is true while bullets belong to the last occurrence of the
	// current block's heading, rather than to a prose lead-in.
	underHeading := false
	var currentSection *Section
	var inArguments, inAttributes bool
	var sawRequiredByline bool // true between a "required:" byline and the next list

	// blockAnchors maps a heading's GitHub anchor slug to the primary block
	// name it defines, so sibling bullets that link to a shared subsection
	// (e.g. `management` - ... See [Endpoint](#endpoint)) can be resolved to
	// that subsection's documented attributes.
	blockAnchors := map[string]string{}

	// closeSection finalizes the current section's EndOffset and the end of
	// its open extent, the one assignSection appended last.
	closeSection := func(endOffset int) {
		if currentSection == nil {
			return
		}
		if currentSection.EndOffset == 0 {
			currentSection.EndOffset = endOffset
		}
		if e := &currentSection.Extents[len(currentSection.Extents)-1]; e.End == 0 {
			e.End = endOffset
		}
	}

	// headingStartOffset returns the byte offset of a heading's first byte
	// (the '#' character), found by walking back from Goldmark's content
	// start to the previous newline. An empty heading ("## ") has no lines,
	// so its block position is used instead; without it the offset was 0,
	// which closed the previous section at 0.
	headingStartOffset := func(heading *ast.Heading) int {
		startOff := 0
		if lines := heading.Lines(); lines.Len() > 0 {
			startOff = lines.At(0).Start
		} else if p := heading.Pos(); p > 0 {
			startOff = p
		}
		for startOff > 0 && source[startOff-1] != '\n' {
			startOff--
		}
		return startOff
	}

	// assignSection records a freshly discovered top-level section and makes it
	// the current accumulator target for paragraphs and code blocks that follow.
	// Only the first occurrence of each section is captured — duplicate headings
	// keep pointing at the first one so rules can still reason about "the"
	// section without the walker silently replacing it. Each occurrence's
	// range is still recorded in Extents.
	assignSection := func(field **Section, heading *ast.Heading, text string) {
		startOff := headingStartOffset(heading)
		closeSection(startOff)
		if *field == nil {
			*field = &Section{Heading: heading, Text: text, StartOffset: startOff}
		}
		(*field).Extents = append((*field).Extents, Extent{Start: startOff})
		currentSection = *field
	}

	_ = ast.Walk(tree, func(node ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering {
			return ast.WalkContinue, nil
		}

		switch n := node.(type) {
		case *ast.Heading:
			headingText := string(n.Text(source))

			if n.Level == 1 {
				assignSection(&doc.Sections.Title, n, headingText)
				inArguments = false
				inAttributes = false
				sawRequiredByline = false
				return ast.WalkSkipChildren, nil
			}

			if n.Level == 2 {
				underHeading = false
				orphaned = false
				listSinceHeading = false
				activeProse = -1
				inArguments = isSectionHeading(headingText, opts.ArgumentsHeading, "Argument", opts.Tfplugindocs)
				inAttributes = !inArguments && isSectionHeading(headingText, opts.AttributesHeading, "Attribute", opts.Tfplugindocs)
				sawRequiredByline = false
				group = ""

				// Argument and Attribute sections use prefix matching so
				// both "Argument Reference" (canonical) and "Arguments"
				// (alternate) classify correctly. The other canonical
				// sections use exact heading text so similarly named
				// custom sections (e.g. "Importing", "Import Notes",
				// "Examples") are recorded as unknown headings rather
				// than absorbed into a canonical section.
				switch {
				case inArguments:
					currentBlockName = ""
					currentBlockAliases = nil
					ensureBlock(doc.ArgumentBlocks, "", headingText)
					assignSection(&doc.Sections.Arguments, n, headingText)
				case inAttributes:
					currentBlockName = ""
					currentBlockAliases = nil
					ensureBlock(doc.AttributeBlocks, "", headingText)
					assignSection(&doc.Sections.Attributes, n, headingText)
				case headingText == "Example Usage":
					assignSection(&doc.Sections.Example, n, headingText)
				case headingText == "Timeouts":
					assignSection(&doc.Sections.Timeouts, n, headingText)
				case headingText == "Import":
					assignSection(&doc.Sections.Import, n, headingText)
				case headingText == "Signature":
					assignSection(&doc.Sections.Signature, n, headingText)
				default:
					// Unknown level-2 section — record it for the structural
					// rule and stop accumulating into any recognized section.
					// Close the previously active section first so its
					// EndOffset doesn't bleed past the unknown heading.
					unknownStart := headingStartOffset(n)
					closeSection(unknownStart)
					doc.Sections.UnknownHeadings = append(doc.Sections.UnknownHeadings, ChildHeading{
						Level:       2,
						Text:        headingText,
						Line:        nodeLineNumber(n, idx),
						StartOffset: unknownStart,
					})
					currentSection = nil
				}
				return ast.WalkSkipChildren, nil
			}

			if n.Level >= 3 && opts.Tfplugindocs && inArguments && isTfplugindocsGroup(headingText) {
				// A root group heading: what follows are root fields.
				group = headingText
				currentBlockName = ""
				currentBlockAliases = nil
				underHeading, orphaned, listSinceHeading = false, false, false
				activeProse = -1
				if currentSection != nil {
					currentSection.ChildHeadings = append(currentSection.ChildHeadings, ChildHeading{Level: n.Level, Text: headingText, Line: nodeLineNumber(n, idx), StartOffset: headingStartOffset(n)})
				}
				return ast.WalkSkipChildren, nil
			}

			if n.Level >= 3 && (inArguments || inAttributes) {
				group = ""
				blockNames := templates.MatchAll(headingText)
				if opts.Tfplugindocs {
					// tfplugindocs's own heading form is the only block
					// heading; any other heading in ## Schema (a custom
					// template's "### Example: ...") documents no block.
					blockNames = nil
					if p := matchTemplate("Nested Schema for `{Path}`", strings.TrimSpace(headingText)); p != "" {
						blockNames = []string{p}
					}
				}
				orphaned = len(blockNames) == 0
				underHeading = !orphaned
				listSinceHeading = false
				activeProse = -1
				if orphaned {
					currentBlockAliases = nil
					doc.Orphans = append(doc.Orphans, Orphan{
						Line: nodeLineNumber(n, idx), Text: headingText, InAttributes: inAttributes,
					})
					orphanIdx = len(doc.Orphans) - 1
				}
				if len(blockNames) > 0 {
					currentBlockName = blockNames[0]
					sawRequiredByline = false
					if slug := headingAnchorSlug(headingText); slug != "" {
						if _, seen := blockAnchors[slug]; !seen {
							blockAnchors[slug] = blockNames[0]
						}
					}
					headingLine := nodeLineNumber(n, idx)
					for _, bn := range blockNames {
						target := doc.AttributeBlocks
						if inArguments {
							target = doc.ArgumentBlocks
						}
						_, existed := target[bn]
						existingHeading := ""
						if existed {
							existingHeading = target[bn].Heading
						}
						ensureBlock(target, bn, headingText)
						b := target[bn]
						switch {
						case !existed:
							// Brand-new block created by this heading — the normal case.
						case existingHeading == "":
							// The entry pre-existed without a heading: its content was
							// routed here from an earlier physical location (a dot-path
							// reference or a malformed bullet). Record that it spans more
							// than one physical subsection so the misplacement rule will
							// not collapse a single "move this subsection" over content
							// the heading move would not relocate.
							if len(b.Attributes) > 0 || len(b.MalformedAttributes) > 0 {
								b.SpansSubsections = true
							}
							b.Heading = headingText
						default:
							// A later heading normalized to the same block key: the entry
							// now covers two physical subsections, so a single collapse
							// cannot relocate both.
							b.SpansSubsections = true
						}
						if b.HeadingLine == 0 {
							b.HeadingLine = headingLine
						}
						b.Occurrences = append(b.Occurrences, Occurrence{Heading: headingText, Line: headingLine})
					}
					currentBlockAliases = blockNames[1:]
				}
				if currentSection != nil {
					currentSection.ChildHeadings = append(currentSection.ChildHeadings, ChildHeading{Level: n.Level, Text: headingText, Line: nodeLineNumber(n, idx), StartOffset: headingStartOffset(n)})
				}
				return ast.WalkSkipChildren, nil
			}

			// Level >= 3 heading outside arguments/attributes — still record
			// as a child heading of the current section (e.g. ### Basic Usage
			// inside ## Example Usage).
			if n.Level >= 3 && currentSection != nil {
				currentSection.ChildHeadings = append(currentSection.ChildHeadings, ChildHeading{Level: n.Level, Text: headingText, Line: nodeLineNumber(n, idx), StartOffset: headingStartOffset(n)})
			}

			return ast.WalkSkipChildren, nil

		case *ast.FencedCodeBlock:
			if currentSection != nil {
				currentSection.FencedCodeBlocks = append(currentSection.FencedCodeBlocks, n)
			}
			return ast.WalkSkipChildren, nil

		case *ast.Paragraph:
			if currentSection != nil {
				currentSection.Paragraphs = append(currentSection.Paragraphs, n)
			}
			if opts.Tfplugindocs && inArguments {
				if g, ok := strings.CutSuffix(strings.TrimSpace(string(n.Text(source))), ":"); ok && isTfplugindocsGroup(g) {
					group = g
					return ast.WalkSkipChildren, nil
				}
			}
			// Detect "required:" / "optional:" bylines preceding lists.
			// "required:" sets sawRequiredByline; the next list-bearing block
			// will be marked split.
			if inArguments {
				paraText := strings.ToLower(strings.TrimSpace(string(n.Text(source))))
				if strings.Contains(paraText, "arguments are required:") {
					sawRequiredByline = true
				}
			}
			// Detect a legacy prose lead-in that introduces a nested block's
			// attributes without a heading (e.g. "The `x[0].y[0]` block also
			// exports:"). Route the following list to that dot-path block,
			// exactly as a `#### x.y` heading would.
			if inArguments || inAttributes {
				text := string(n.Text(source))
				if path, ok := NestedBlockLeadIn(text); ok {
					underHeading = false
					orphaned = false
					listSinceHeading = false
					activeProse = -1
					currentBlockName = path
					currentBlockAliases = nil
					sawRequiredByline = false
					target := doc.ArgumentBlocks
					if inAttributes {
						target = doc.AttributeBlocks
					}
					ensureBlock(target, path, "")
				} else if proseIntroducesOtherBlock(text, proseCurrent(currentBlockName, orphaned)) {
					doc.ProseLeadIns = append(doc.ProseLeadIns, ProseLeadIn{
						Line: nodeLineNumber(n, idx), Text: strings.TrimSpace(text), InAttributes: inAttributes, Section: currentBlockName,
						AfterHeading: !listSinceHeading, Orphaned: orphaned,
					})
					activeProse = len(doc.ProseLeadIns) - 1
				}
			}
			return ast.WalkSkipChildren, nil

		case *ast.List:
			if !inArguments && !inAttributes {
				// Capture list items into the current section (e.g. Timeouts).
				if currentSection != nil {
					for child := n.FirstChild(); child != nil; child = child.NextSibling() {
						if li, ok := child.(*ast.ListItem); ok {
							if item := parseSectionListItem(li, source); item.Name != "" {
								item.Line = nodeLineNumber(li, idx)
								currentSection.ListItems = append(currentSection.ListItems, item)
							}
						}
					}
				}
				return ast.WalkSkipChildren, nil
			}

			target := doc.ArgumentBlocks
			if inAttributes {
				target = doc.AttributeBlocks
			}

			block := target[currentBlockName]
			if orphaned {
				// Collect plain bullets into a discarded block. Dot-path
				// reference bullets name their own path and are still routed.
				block = &DocBlock{}
			}
			if block == nil {
				return ast.WalkSkipChildren, nil
			}
			listSinceHeading = true
			prose := activeProse

			// If we saw a "required:" byline before this list, mark the block as split.
			if inArguments && sawRequiredByline {
				block.SplitByLabel = true
				sawRequiredByline = false
			}
			if opts.Tfplugindocs {
				// tfplugindocs sorts each group on its own.
				block.SplitByLabel = true
			}

			for child := n.FirstChild(); child != nil; child = child.NextSibling() {
				if li, ok := child.(*ast.ListItem); ok {
					line := nodeLineNumber(li, idx)
					if opts.Tfplugindocs {
						if attr := parseTfplugindocsItem(li, source, group); attr.Name != "" {
							attr.Line = line
							block.Attributes = append(block.Attributes, attr)
							if underHeading && !orphaned {
								appendToLastOccurrence(block, attr)
							}
							if orphaned && orphanIdx >= 0 {
								doc.Orphans[orphanIdx].Bullets = append(doc.Orphans[orphanIdx].Bullets, attr)
							}
						}
						continue
					}
					attr := parseListItem(li, source)
					if attr.Name != "" {
						attr.Line = line
						block.Attributes = append(block.Attributes, attr)
						if underHeading && !orphaned {
							appendToLastOccurrence(block, attr)
						}
						if prose >= 0 {
							doc.ProseLeadIns[prose].Bullets = append(doc.ProseLeadIns[prose].Bullets, attr)
						}
						if orphaned && orphanIdx >= 0 && prose < 0 {
							doc.Orphans[orphanIdx].Bullets = append(doc.Orphans[orphanIdx].Bullets, attr)
						}
						// Flag attributes with malformed separator (e.g. `mode`- instead of `mode` -).
						if hasMalformedSeparator(li, source, attr.Name) {
							block.MalformedAttributes = append(block.MalformedAttributes, MalformedAttr{Name: attr.Name, Line: line})
						}
						// Mirror to alias blocks (combined headings).
						for _, alias := range currentBlockAliases {
							if ab := target[alias]; ab != nil {
								ab.Attributes = append(ab.Attributes, attr)
								if underHeading {
									appendToLastOccurrence(ab, attr)
								}
							}
						}
						// Capture inline-indented nested attributes (e.g. the
						// fields of a list(object({...})) documented as
						// sub-bullets) into a dot-path keyed block.
						switch {
						case captureNested && prose >= 0:
							captured := make(map[string]*DocBlock)
							captureNestedAttrs(li, attr.Name, captured, source, idx)
							pl := &doc.ProseLeadIns[prose]
							for _, rel := range slices.Sorted(maps.Keys(captured)) {
								if pl.Nested == nil {
									pl.Nested = make(map[string][]DocAttribute)
								}
								pl.Nested[rel] = append(pl.Nested[rel], captured[rel].Attributes...)
								if !orphaned {
									key := joinDocPath(currentBlockName, rel)
									ensureBlock(target, key, "")
									target[key].Attributes = append(target[key].Attributes, captured[rel].Attributes...)
								}
							}
						case captureNested && !orphaned:
							captureNestedAttrs(li, joinDocPath(currentBlockName, attr.Name), target, source, idx)
						}
					} else if ref := parseNestedRef(li, source); ref.Parent != "" {
						// A dot-notation reference (e.g. `network[*].private_ip`)
						// in the current section. Route it to the parent block's
						// implicit DocBlock in the same section type so coverage
						// checks find it under the nested path.
						refAttr := DocAttribute{
							Name:        ref.Attribute,
							Description: ref.Description,
							ReadOnly:    ref.ReadOnly,
							Required:    ref.Required,
							Optional:    ref.Optional,
							Line:        line,
						}
						ensureBlock(target, ref.Parent, "")
						target[ref.Parent].Attributes = append(target[ref.Parent].Attributes, refAttr)
					} else if name := malformedAttrName(li, source); name != "" {
						block.MalformedAttributes = append(block.MalformedAttributes, MalformedAttr{Name: name, Line: line})
					}
				}
			}
			return ast.WalkSkipChildren, nil
		}

		return ast.WalkContinue, nil
	})

	// Finalize the last section's EndOffset.
	closeSection(len(source))

	// Expose the heading anchor map so coverage can resolve sibling bullets
	// that point at a shared subsection (see Document.BlockAnchors).
	doc.BlockAnchors = blockAnchors
}

// isSectionHeading reports whether a level-2 heading opens a reference
// section: it equals the configured heading, or, outside the tfplugindocs
// style, begins with prefix ("Argument" or "Attribute"), which accepts both
// "Argument Reference" and the "Arguments Reference" some providers use.
func isSectionHeading(text, configured, prefix string, tfplugindocs bool) bool {
	if configured != "" && text == configured {
		return true
	}
	return !tfplugindocs && strings.HasPrefix(text, prefix)
}

// isTfplugindocsGroup reports whether s names a tfplugindocs field group.
func isTfplugindocsGroup(s string) bool {
	return s == "Required" || s == "Optional" || s == "Read-Only"
}

// parseTfplugindocsItem reads a tfplugindocs field bullet,
// "- `name` (Type, Sensitive, Deprecated) Description", or the older
// "- **name** (Type) Description", labeling it from group. A bullet that
// doesn't begin with a code span or bold name isn't a field and yields an
// empty DocAttribute.
func parseTfplugindocsItem(li *ast.ListItem, source []byte, group string) DocAttribute {
	var para ast.Node
	for c := li.FirstChild(); c != nil && para == nil; c = c.NextSibling() {
		switch c.(type) {
		case *ast.TextBlock, *ast.Paragraph:
			para = c
		}
	}
	if para == nil {
		return DocAttribute{}
	}
	first := para.FirstChild()
	switch f := first.(type) {
	case *ast.CodeSpan:
	case *ast.Emphasis:
		if f.Level != 2 {
			return DocAttribute{}
		}
	default:
		return DocAttribute{}
	}
	name := string(first.Text(source))
	if name == "" || strings.ContainsAny(name, " .[]*") {
		return DocAttribute{}
	}
	attr := DocAttribute{
		Name:       name,
		Required:   group == "Required",
		Optional:   group == "Optional",
		ReadOnly:   group == "Read-Only",
		LinkAnchor: firstAnchorLink(li),
	}
	// The raw text keeps the name's markup: drop the "`name`" or "**name**".
	raw := strings.TrimSpace(string(para.Text(source)))
	rest := raw
	for _, mark := range []string{"`", "**"} {
		if after, ok := strings.CutPrefix(raw, mark+name+mark); ok {
			rest = strings.TrimSpace(after)
			break
		}
	}
	// tfplugindocs always writes "(Type...)" after the name. A bullet
	// without it, such as "* `log` - ..." or "- `\"geo\"`: ..." in a
	// description's own list of values, isn't a field.
	traits, after, ok := strings.Cut(strings.TrimPrefix(rest, "("), ")")
	if !ok || !strings.HasPrefix(rest, "(") {
		return DocAttribute{}
	}
	for t := range strings.SplitSeq(traits, ",") {
		if strings.TrimSpace(t) == "Deprecated" {
			attr.Deprecated = true
		}
	}
	rest = strings.TrimSpace(after)
	attr.Description = rest
	return attr
}

// parseSectionListItem extracts a name/value pair from a list item in a
// non-argument section (e.g. Timeouts: * `create` - (Default `60m`)).
func parseSectionListItem(li *ast.ListItem, source []byte) SectionListItem {
	var rawText string
	for child := li.FirstChild(); child != nil; child = child.NextSibling() {
		switch c := child.(type) {
		case *ast.TextBlock:
			rawText = string(c.Text(source))
		case *ast.Paragraph:
			rawText = string(c.Text(source))
		}
		if rawText != "" {
			break
		}
	}
	if rawText == "" {
		return SectionListItem{}
	}

	parts := strings.SplitN(rawText, " - ", 2)
	if len(parts) < 1 {
		return SectionListItem{}
	}
	name := strings.Trim(strings.TrimSpace(parts[0]), "`")
	if name == "" || strings.Contains(name, " ") {
		return SectionListItem{}
	}
	var value string
	if len(parts) == 2 {
		value = strings.TrimSpace(parts[1])
	}
	return SectionListItem{Name: name, Value: value}
}

// hasMalformedSeparator checks if the raw source for a list item has a
// backtick-dash pattern (`name`- ) instead of the correct `name` - format.
// lineIndex maps byte offsets to 1-based line numbers. It stores the ascending
// offsets of every newline byte once, so a lookup is an O(log n) binary search
// rather than an O(offset) prefix rescan. Building it once per parse and
// reusing it for every node keeps line resolution near-linear over the whole
// document instead of quadratic in paragraph-heavy files.
type lineIndex struct {
	newlines []int // ascending offsets of '\n' bytes in the source
}

// newLineIndex records the offset of every newline byte in source.
func newLineIndex(source []byte) *lineIndex {
	newlines := make([]int, 0, bytes.Count(source, []byte{'\n'}))
	for i, b := range source {
		if b == '\n' {
			newlines = append(newlines, i)
		}
	}
	return &lineIndex{newlines: newlines}
}

// lineAt returns the 1-based line number containing byte offset. The count of
// newlines strictly before offset equals the insertion index returned by the
// binary search (newline offsets are distinct), so the line number is that
// index plus one — identical to bytes.Count(source[:offset], "\n") + 1.
func (li *lineIndex) lineAt(offset int) int {
	i, _ := slices.BinarySearch(li.newlines, offset)
	return i + 1
}

// nodeLineNumber returns the 1-based line number of a block node by inspecting
// its first line segment or recursing into its first child.
func nodeLineNumber(n ast.Node, idx *lineIndex) int {
	if lines := n.Lines(); lines.Len() > 0 {
		return idx.lineAt(lines.At(0).Start)
	}
	// ListItem often has no direct lines; check first child.
	if fc := n.FirstChild(); fc != nil {
		if lines := fc.Lines(); lines.Len() > 0 {
			return idx.lineAt(lines.At(0).Start)
		}
	}
	return 0
}

func hasMalformedSeparator(li *ast.ListItem, source []byte, name string) bool {
	for child := li.FirstChild(); child != nil; child = child.NextSibling() {
		var raw string
		switch c := child.(type) {
		case *ast.TextBlock:
			raw = string(c.Text(source))
		case *ast.Paragraph:
			raw = string(c.Text(source))
		}
		if raw != "" {
			// Look for `name`- (no space between closing backtick and dash)
			return strings.Contains(raw, "`"+name+"`-")
		}
	}
	return false
}

func ensureBlock(blocks map[string]*DocBlock, name, heading string) {
	if _, exists := blocks[name]; !exists {
		blocks[name] = &DocBlock{Name: name, Heading: heading}
	}
}

// joinDocPath joins a parent block path and a child attribute name into a
// dot-path. The root block has an empty path, so its children are keyed by
// bare name.
func joinDocPath(parent, child string) string {
	if parent == "" {
		return child
	}
	return parent + "." + child
}

// firstChildList returns the first nested *ast.List child of a node, or nil.
// In the doc AST a list item that has indented sub-bullets holds them in a
// nested List that follows the item's TextBlock.
func firstChildList(n ast.Node) *ast.List {
	for c := n.FirstChild(); c != nil; c = c.NextSibling() {
		if l, ok := c.(*ast.List); ok {
			return l
		}
	}
	return nil
}

// captureNestedAttrs records a list item's inline-indented sub-attributes into
// the DocBlock keyed by path, recursing so deeper nesting yields deeper
// dot-path blocks. It is a no-op for items with no nested list.
func captureNestedAttrs(li *ast.ListItem, path string, target map[string]*DocBlock, source []byte, idx *lineIndex) {
	sub := firstChildList(li)
	if sub == nil {
		return
	}
	ensureBlock(target, path, "")
	b := target[path]
	for child := sub.FirstChild(); child != nil; child = child.NextSibling() {
		cli, ok := child.(*ast.ListItem)
		if !ok {
			continue
		}
		attr := parseListItem(cli, source)
		if attr.Name == "" {
			continue
		}
		attr.Line = nodeLineNumber(cli, idx)
		b.Attributes = append(b.Attributes, attr)
		captureNestedAttrs(cli, joinDocPath(path, attr.Name), target, source, idx)
	}
}

// titleToSnake converts "Credit Specification" → "credit_specification".
func titleToSnake(s string) string {
	words := strings.Fields(s)
	if len(words) == 0 {
		return ""
	}
	for i, w := range words {
		words[i] = strings.ToLower(w)
	}
	return strings.Join(words, "_")
}

// parseListItem extracts an attribute from a list item.
func parseListItem(li *ast.ListItem, source []byte) DocAttribute {
	var rawText string
	for child := li.FirstChild(); child != nil; child = child.NextSibling() {
		switch c := child.(type) {
		case *ast.TextBlock:
			rawText = string(c.Text(source))
		case *ast.Paragraph:
			rawText = string(c.Text(source))
		}
		if rawText != "" {
			break
		}
	}

	if rawText == "" {
		return DocAttribute{}
	}

	// Primary separator is " - " (with spaces). Also accept "`- " which appears
	// when authors omit the space before the dash: `mode`- (Required) ...
	sep := " - "
	if !strings.Contains(rawText, sep) && strings.Contains(rawText, "`- ") {
		sep = "`- "
		// Re-attach the backtick to the name side so trimming works correctly.
		rawText = strings.Replace(rawText, "`- ", "` - ", 1)
	}
	parts := strings.SplitN(rawText, " - ", 2)
	if len(parts) < 1 {
		return DocAttribute{}
	}

	name := strings.Trim(strings.TrimSpace(parts[0]), "`")
	name = strings.TrimRight(name, "*")

	if name == "" || strings.Contains(name, " ") {
		return DocAttribute{}
	}

	// Names with dots or brackets are dot-notation references, not attribute names.
	if strings.ContainsAny(name, ".[]*") {
		return DocAttribute{}
	}

	attr := DocAttribute{Name: name}
	attr.LinkAnchor = firstAnchorLink(li)

	if len(parts) == 2 {
		desc := parts[1]
		if strings.HasPrefix(desc, "(") {
			end := strings.IndexByte(desc, ')')
			if end > 0 {
				traits := desc[1:end]
				for trait := range strings.SplitSeq(traits, ", ") {
					switch strings.TrimSpace(trait) {
					case "Required":
						attr.Required = true
					case "Optional":
						attr.Optional = true
					case "Read-Only":
						attr.ReadOnly = true
					case "Deprecated", "**Deprecated**":
						attr.Deprecated = true
					default:
						if strings.Contains(trait, "Deprecated") {
							attr.Deprecated = true
						}
					}
				}
				attr.Description = strings.TrimSpace(desc[end+1:])
			}
		} else {
			attr.Description = strings.TrimSpace(desc)
		}
	}

	return attr
}

// NestedRef represents a dot-notation reference to a nested attribute,
// e.g. `network[*].private_ip`, `tags[0].key`, or
// `analyzer_configuration.unused_access_configuration.unused_access_age`.
// These appear in the root Argument Reference / Attribute Reference
// sections as a convenience shorthand when the author doesn't want to
// introduce separate nested block headings, and in tfplugindocs-style
// schemas where deeply-nested attribute paths are documented inline.
type NestedRef struct {
	Parent      string // dot-separated path with array indexers stripped
	Attribute   string // leaf attribute name
	Description string
	Required    bool
	Optional    bool
	ReadOnly    bool
}

// firstAnchorLink returns the target of the first in-page `[text](#anchor)`
// link found in a list item (without the leading '#'), or "" if none. Used to
// resolve sibling bullets that point at a shared subsection, e.g.
// `management` - ... See [Endpoint](#endpoint).
func firstAnchorLink(li *ast.ListItem) string {
	var anchor string
	_ = ast.Walk(li, func(n ast.Node, entering bool) (ast.WalkStatus, error) {
		if !entering || anchor != "" {
			return ast.WalkContinue, nil
		}
		if link, ok := n.(*ast.Link); ok {
			if dest := string(link.Destination); strings.HasPrefix(dest, "#") {
				anchor = strings.TrimPrefix(dest, "#")
				return ast.WalkStop, nil
			}
		}
		return ast.WalkContinue, nil
	})
	return anchor
}

// headingAnchorSlug computes the GitHub-style anchor slug for a heading's text:
// lowercase; spaces become hyphens; hyphens and underscores are kept; all other
// punctuation is dropped. Letters and digits are kept for any script, not just
// ASCII, so a non-ASCII heading like "Über" yields "über" (matching GitHub)
// rather than "ber". Combining marks (\p{M}) are retained, which is essential to
// decomposed Latin (e.g. "Café" as "e"+U+0301) and Indic scripts, so dropping
// them would slug the heading differently than GitHub and flag valid links as
// dead. Connector punctuation (\p{Pc}) is likewise kept in full — not just
// U+005F "_" but also U+203F, U+2040, U+FF3F, etc. Backticks are already
// stripped by goldmark's Text(). For example "Endpoint" -> "endpoint",
// "endpoints Block" -> "endpoints-block",
// "`ec2_configuration` Block" -> "ec2_configuration-block".
//
// This is a general-category approximation of GitHub's slugger, not an exact
// match. GitHub (see github-slugger, the canonical reference) lowercases with
// full Unicode case mapping and removes a specific code-point table rather than
// whole general categories, so this function diverges on rare edge cases: it
// keeps Other_Number characters GitHub strips (e.g. "²", "½"), uses Go's simple
// lowercasing instead of full mapping (e.g. "İ" -> "i" here vs "i"+U+0307 on
// GitHub), and cannot reproduce GitHub's mixed handling of letterlike/
// Alphabetic-property symbols. These characters effectively never appear in
// Terraform provider doc headings, so the approximation is adequate. If exact
// fidelity ever becomes a priority, port github-slugger's algorithm directly —
// full-Unicode ToLower plus its generated rune-removal table
// (https://github.com/Flet/github-slugger, regex.js) translated to Go rune
// ranges — and drive it from GitHub-rendered fixtures rather than extending the
// category predicates below.
func headingAnchorSlug(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case unicode.IsLetter(r), unicode.IsNumber(r), unicode.IsMark(r),
			unicode.Is(unicode.Pc, r), r == '-':
			b.WriteRune(r)
		case r == ' ':
			b.WriteRune('-')
		}
	}
	return b.String()
}

// dedupAnchorSet turns heading slugs (in document order) into the set of
// anchors GitHub actually renders. GitHub guarantees uniqueness against every
// anchor already emitted — not merely repetitions of the same base slug — by
// appending "-1", "-2", ... and incrementing until the candidate is unused.
// For headings "foo", "foo", "foo-1" this yields "foo", "foo-1", "foo-1-1".
// Reproducing the exact algorithm keeps link validation faithful and, because
// the result is a superset of any simpler scheme, avoids false "dead anchor"
// reports. Empty slugs (headings with no slug-able characters) are skipped.
func dedupAnchorSet(slugs []string) map[string]bool {
	set := make(map[string]bool, len(slugs))
	for _, s := range slugs {
		if s == "" {
			continue
		}
		anchor := s
		for i := 1; set[anchor]; i++ {
			anchor = fmt.Sprintf("%s-%d", s, i)
		}
		set[anchor] = true
	}
	return set
}

// NormalizeDotPath strips array indexers ([*], [0], [N]) from each segment of a
// dot path and validates that each segment is a bare identifier. It returns the
// normalized path and true, e.g.
// "catalog_properties[0].data_lake_access_properties[0]" ->
// "catalog_properties.data_lake_access_properties".
func NormalizeDotPath(raw string) (string, bool) {
	segments := strings.Split(raw, ".")
	for i, seg := range segments {
		if j := strings.IndexAny(seg, "[*"); j >= 0 {
			seg = seg[:j]
		}
		if seg == "" || strings.ContainsAny(seg, " \t`") {
			return "", false
		}
		segments[i] = seg
	}
	return strings.Join(segments, "."), true
}

func appendToLastOccurrence(b *DocBlock, attr DocAttribute) {
	if n := len(b.Occurrences); n > 0 {
		b.Occurrences[n-1].Attributes = append(b.Occurrences[n-1].Attributes, attr)
	}
}

// proseCurrent is the block a prose lead-in is compared against: none under
// an unparseable heading, whose bullets belong to no section.
func proseCurrent(current string, orphaned bool) string {
	if orphaned {
		return ""
	}
	return current
}

// proseIntroducesOtherBlock reports whether a paragraph might introduce a list
// for some block other than current: it ends with a colon and names, in
// backticks, something whose last dot segment isn't current's leaf. Only a
// candidate; the check package decides against the schema. "The
// `cloudwatch_logs` object takes the following arguments:" does; a byline
// with no backticked name, or "The `rule` block also supports:" under a
// `rule` heading, doesn't.
func proseIntroducesOtherBlock(text, current string) bool {
	if !strings.HasSuffix(strings.TrimSpace(text), ":") {
		return false
	}
	leaf := current
	if i := strings.LastIndex(leaf, "."); i >= 0 {
		leaf = leaf[i+1:]
	}
	named := false
	for i, part := range strings.Split(text, "`") {
		if i%2 == 0 || part == "" {
			continue
		}
		name, _ := NormalizeDotPath(part)
		if name == "" {
			continue
		}
		named = true
		if j := strings.LastIndex(name, "."); j >= 0 {
			name = name[j+1:]
		}
		if name == leaf {
			return false
		}
	}
	return named
}

// NestedBlockLeadIn recognizes a legacy prose sentence that introduces a nested
// block's attributes in place of a heading, e.g.
//
//	The `catalog_properties[0].data_lake_access_properties[0]` block also exports:
//
// It returns the normalized dot-path (array indexers stripped) and true. Only
// dotted or indexed paths are recognized — single-name blocks use headings, and
// requiring a "." or "[" keeps ordinary prose from being treated as a block
// boundary. The trailing "supports"/"exports" + ":" signals that a list follows.
func NestedBlockLeadIn(text string) (string, bool) {
	s := strings.TrimSpace(strings.ReplaceAll(text, "`", ""))
	if !strings.HasSuffix(s, ":") {
		return "", false
	}
	fields := strings.Fields(s)
	if len(fields) < 3 || !strings.EqualFold(fields[0], "the") || !strings.EqualFold(fields[2], "block") {
		return "", false
	}
	lower := strings.ToLower(s)
	if !strings.Contains(lower, "support") && !strings.Contains(lower, "export") {
		return "", false
	}
	token := fields[1]
	if !strings.ContainsAny(token, ".[") {
		return "", false
	}
	return NormalizeDotPath(token)
}

// parseNestedRef detects list items whose name is a dot-notation reference
// and returns the parsed parent/attribute/description triple. Supports:
//
//   - Single-level: `network[*].private_ip`, `tags[0].key`, `network.private_ip`
//   - Multi-level: `a.b.c.attr`, `parent.child[*].grandchild.attr`
//
// The leaf segment becomes Attribute; everything before the last dot
// becomes Parent (with array indexers like [*] or [0] stripped from each
// segment). Returns a zero NestedRef if the item is not a dot-notation
// reference.
func parseNestedRef(li *ast.ListItem, source []byte) NestedRef {
	var rawText string
	for child := li.FirstChild(); child != nil; child = child.NextSibling() {
		switch c := child.(type) {
		case *ast.TextBlock:
			rawText = string(c.Text(source))
		case *ast.Paragraph:
			rawText = string(c.Text(source))
		}
		if rawText != "" {
			break
		}
	}
	if rawText == "" {
		return NestedRef{}
	}

	parts := strings.SplitN(rawText, " - ", 2)
	name := strings.Trim(strings.TrimSpace(parts[0]), "`")
	if !strings.Contains(name, ".") {
		return NestedRef{}
	}

	// Split on the LAST dot so multi-level paths like
	// "analyzer_configuration.unused_access_configuration.unused_access_age"
	// produce parent="analyzer_configuration.unused_access_configuration"
	// and attribute="unused_access_age".
	lastDot := strings.LastIndex(name, ".")
	parentRaw := name[:lastDot]
	attribute := name[lastDot+1:]
	if parentRaw == "" || attribute == "" {
		return NestedRef{}
	}
	if strings.ContainsAny(attribute, " .[]*") {
		return NestedRef{}
	}

	// Strip array indexers ([*], [0], [N]) from each parent segment so
	// `network[*].private_ip` and `network.private_ip` both produce
	// parent="network", and `parent[*].child.attr` produces
	// parent="parent.child".
	segments := strings.Split(parentRaw, ".")
	for i, seg := range segments {
		if j := strings.IndexAny(seg, "[*"); j >= 0 {
			seg = seg[:j]
		}
		if seg == "" || strings.ContainsAny(seg, " ") {
			return NestedRef{}
		}
		segments[i] = seg
	}
	parent := strings.Join(segments, ".")

	ref := NestedRef{Parent: parent, Attribute: attribute}
	if len(parts) == 2 {
		desc := parts[1]
		if strings.HasPrefix(desc, "(") {
			if end := strings.IndexByte(desc, ')'); end > 0 {
				traits := desc[1:end]
				for trait := range strings.SplitSeq(traits, ", ") {
					switch strings.TrimSpace(trait) {
					case "Required":
						ref.Required = true
					case "Optional":
						ref.Optional = true
					case "Read-Only":
						ref.ReadOnly = true
					}
				}
				ref.Description = strings.TrimSpace(desc[end+1:])
			}
		} else {
			ref.Description = strings.TrimSpace(desc)
		}
	}
	return ref
}

// malformedAttrName detects list items that look like attributes but are missing
// the standard " - " separator (e.g., using no dash, em-dash, or missing space).
func malformedAttrName(li *ast.ListItem, source []byte) string {
	var rawText string
	for child := li.FirstChild(); child != nil; child = child.NextSibling() {
		switch c := child.(type) {
		case *ast.TextBlock:
			rawText = string(c.Text(source))
		case *ast.Paragraph:
			rawText = string(c.Text(source))
		}
		if rawText != "" {
			break
		}
	}
	if rawText == "" {
		return ""
	}

	// Already has " - " — parseListItem should have handled it
	if strings.Contains(rawText, " - ") {
		return ""
	}

	// Look for pattern: name (Required|Optional|Read-Only) or name – (with em-dash)
	// Extract potential name (first word, no spaces, looks like snake_case)
	parts := strings.Fields(rawText)
	if len(parts) < 2 {
		return ""
	}
	// Strip surrounding backticks and a trailing dash that appears when the
	// author writes `name`- with no space before the dash.
	name := strings.Trim(parts[0], "`")
	name = strings.TrimRight(name, "-")
	name = strings.TrimRight(name, "`")
	if name == "" || strings.Contains(name, " ") || name != strings.ToLower(name) {
		return ""
	}
	if strings.ContainsAny(name, ".[]*`") {
		return ""
	}

	// Check if what follows looks like (Required), (Optional), or a dash variant
	rest := rawText[len(parts[0]):]
	rest = strings.TrimSpace(rest)
	if strings.HasPrefix(rest, "(") || strings.HasPrefix(rest, "\u2013") || strings.HasPrefix(rest, "\u2014") {
		return name
	}
	// "- (" with missing leading space
	if strings.HasPrefix(rest, "-(") || strings.HasPrefix(rest, "- (") {
		return name
	}

	return ""
}
