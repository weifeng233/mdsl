package mdsl

import (
	"fmt"
	"strconv"
	"strings"
	"unicode"
)

// SourceLoc records where a declaration appeared in an .mdsl file.
type SourceLoc struct {
	File string `json:"file,omitempty"`
	Line int    `json:"line,omitempty"`
}

// SkippedConstraint records a parsed top-level `constraint` block whose
// runtime expression evaluation is not implemented yet.
type SkippedConstraint struct {
	Name   string    `json:"name,omitempty"`
	Source SourceLoc `json:"source,omitempty"`
}

// Document represents the parsed AST/IR entries of a single .mdsl source file.
type Document struct {
	Path               string
	Imports            []string
	Enums              map[string][]string
	Protocols          map[string]*Protocol
	ProtocolOrder      []string
	Registries         map[string]*Registry
	RegistryOrder      []string
	Policies           map[string]*Policy
	PolicyOrder        []string
	Models             map[string]*Model
	ModelOrder         []string
	SkippedConstraints []SkippedConstraint
	RawModelBlocks     map[string]string // model ID -> raw block text (including leading /// doc)
	RawModelSection    string            // all model blocks concatenated in original order
}

// Registry represents a parsed `registry "<id>" { ... }` block.
type Registry struct {
	ID     string    `json:"id"`
	Doc    string    `json:"doc,omitempty"`
	Source SourceLoc `json:"source,omitempty"`
	Map    *Node     `json:"map"`
}

// Policy represents a parsed `policy "<id>" { ... }` block.
type Policy struct {
	ID     string    `json:"id"`
	Doc    string    `json:"doc,omitempty"`
	Source SourceLoc `json:"source,omitempty"`
	Map    *Node     `json:"map"`
}

type tokKind int

const (
	tokEOF tokKind = iota
	tokIdent
	tokString
	tokNumber
	tokMoney
	tokLBrace
	tokRBrace
	tokLBracket
	tokRBracket
	tokLParen
	tokRParen
	tokColon
	tokComma
	tokOp
	tokDoc
)

type token struct {
	kind  tokKind
	val   string
	line  int
	start int
	end   int
}

// ParseSource parses native .mdsl source text into a Document.
func ParseSource(path, src string) (*Document, error) {
	toks, err := lexMDSL(src)
	if err != nil {
		return nil, fmt.Errorf("mdsl %s: %w", path, err)
	}
	p := &parser{path: path, src: src, toks: toks}
	return p.parseDocument()
}

func lexMDSL(src string) ([]token, error) {
	var toks []token
	line := 1
	i := 0
	n := len(src)

	for i < n {
		c := src[i]
		if c == '\n' {
			line++
			i++
			continue
		}
		if c == ' ' || c == '\t' || c == '\r' {
			i++
			continue
		}
		if c == '#' {
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}
		if c == '/' && i+1 < n && src[i+1] == '/' {
			start := i
			if i+2 < n && src[i+2] == '/' {
				i += 3
				txtStart := i
				for i < n && src[i] != '\n' {
					i++
				}
				toks = append(toks, token{kind: tokDoc, val: strings.TrimSpace(src[txtStart:i]), line: line, start: start, end: i})
				continue
			}
			for i < n && src[i] != '\n' {
				i++
			}
			continue
		}

		switch c {
		case '{':
			toks = append(toks, token{kind: tokLBrace, val: "{", line: line, start: i, end: i + 1})
			i++
			continue
		case '}':
			toks = append(toks, token{kind: tokRBrace, val: "}", line: line, start: i, end: i + 1})
			i++
			continue
		case '[':
			toks = append(toks, token{kind: tokLBracket, val: "[", line: line, start: i, end: i + 1})
			i++
			continue
		case ']':
			toks = append(toks, token{kind: tokRBracket, val: "]", line: line, start: i, end: i + 1})
			i++
			continue
		case '(':
			toks = append(toks, token{kind: tokLParen, val: "(", line: line, start: i, end: i + 1})
			i++
			continue
		case ')':
			toks = append(toks, token{kind: tokRParen, val: ")", line: line, start: i, end: i + 1})
			i++
			continue
		case ':':
			toks = append(toks, token{kind: tokColon, val: ":", line: line, start: i, end: i + 1})
			i++
			continue
		case ',':
			toks = append(toks, token{kind: tokComma, val: ",", line: line, start: i, end: i + 1})
			i++
			continue
		}

		if i+1 < n {
			two := src[i : i+2]
			if two == "&&" || two == "||" || two == "==" || two == "!=" || two == "<=" || two == ">=" || two == "->" {
				toks = append(toks, token{kind: tokOp, val: two, line: line, start: i, end: i + 2})
				i += 2
				continue
			}
		}
		if c == '!' || c == '<' || c == '>' {
			toks = append(toks, token{kind: tokOp, val: string(c), line: line, start: i, end: i + 1})
			i++
			continue
		}

		if c == '"' {
			start := i
			startLine := line
			i++
			var sb strings.Builder
			closed := false
			for i < n {
				ch := src[i]
				if ch == '"' {
					i++
					closed = true
					break
				}
				if ch == '\n' {
					line++
					sb.WriteByte(ch)
					i++
					continue
				}
				if ch == '\\' && i+1 < n {
					i++
					switch src[i] {
					case '"':
						sb.WriteByte('"')
					case '\\':
						sb.WriteByte('\\')
					case '/':
						sb.WriteByte('/')
					case 'n':
						sb.WriteByte('\n')
					case 't':
						sb.WriteByte('\t')
					case 'r':
						sb.WriteByte('\r')
					case 'u':
						if i+4 < n {
							if r, err := strconv.ParseInt(src[i+1:i+5], 16, 32); err == nil {
								sb.WriteRune(rune(r))
								i += 4
							}
						}
					default:
						sb.WriteByte(src[i])
					}
					i++
					continue
				}
				sb.WriteByte(ch)
				i++
			}
			if !closed {
				return nil, fmt.Errorf("line %d: unterminated string", startLine)
			}
			toks = append(toks, token{kind: tokString, val: sb.String(), line: startLine, start: start, end: i})
			continue
		}

		if c == '$' {
			start := i
			i++
			numStart := i
			for i < n && (isDigit(src[i]) || src[i] == '_' || src[i] == '.') {
				i++
			}
			if i == numStart {
				return nil, fmt.Errorf("line %d: invalid money literal", line)
			}
			toks = append(toks, token{kind: tokMoney, val: src[numStart:i], line: line, start: start, end: i})
			continue
		}

		if isDigit(c) || (c == '-' && i+1 < n && isDigit(src[i+1])) {
			start := i
			if c == '-' {
				i++
			}
			for i < n && (isDigit(src[i]) || src[i] == '_') {
				i++
			}
			if i < n && src[i] == '.' && i+1 < n && isDigit(src[i+1]) {
				i++
				for i < n && (isDigit(src[i]) || src[i] == '_') {
					i++
				}
			}
			toks = append(toks, token{kind: tokNumber, val: src[start:i], line: line, start: start, end: i})
			continue
		}

		if isIdentStart(c) {
			start := i
			i++
			for i < n {
				// Stop before `->` so `foo->bar` tokenizes as `foo`, `->`, `bar`.
				if src[i] == '-' && i+1 < n && src[i+1] == '>' {
					break
				}
				if !isIdentChar(src[i]) {
					break
				}
				i++
			}
			toks = append(toks, token{kind: tokIdent, val: src[start:i], line: line, start: start, end: i})
			continue
		}

		return nil, fmt.Errorf("line %d: unexpected character %q", line, c)
	}
	toks = append(toks, token{kind: tokEOF, line: line, start: n, end: n})
	return toks, nil
}

func isDigit(b byte) bool { return b >= '0' && b <= '9' }
func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_'
}
func isIdentChar(b byte) bool {
	return isIdentStart(b) || isDigit(b) || b == '.' || b == '-'
}

type parser struct {
	path string
	src  string
	toks []token
	pos  int
}

func (p *parser) peek() token {
	if p.pos >= len(p.toks) {
		return token{kind: tokEOF}
	}
	return p.toks[p.pos]
}

func (p *parser) peekAt(offset int) token {
	idx := p.pos + offset
	if idx < 0 || idx >= len(p.toks) {
		return token{kind: tokEOF}
	}
	return p.toks[idx]
}

func (p *parser) next() token {
	t := p.peek()
	if p.pos < len(p.toks) {
		p.pos++
	}
	return t
}

func (p *parser) expect(k tokKind) (token, error) {
	t := p.next()
	if t.kind != k {
		return t, fmt.Errorf("line %d: unexpected token %q", t.line, t.val)
	}
	return t, nil
}

func (p *parser) parseDocument() (*Document, error) {
	doc := &Document{
		Path:           p.path,
		Enums:          map[string][]string{},
		Protocols:      map[string]*Protocol{},
		Registries:     map[string]*Registry{},
		Policies:       map[string]*Policy{},
		Models:         map[string]*Model{},
		RawModelBlocks: map[string]string{},
	}
	var rawModels []string

	for p.peek().kind != tokEOF {
		var docs []string
		docStart := -1
		for p.peek().kind == tokDoc {
			t := p.next()
			if docStart < 0 {
				docStart = t.start
			}
			docs = append(docs, t.val)
		}
		if p.peek().kind == tokEOF {
			break
		}
		kw := p.next()
		if kw.kind != tokIdent {
			return nil, fmt.Errorf("line %d: expected top-level declaration, got %q", kw.line, kw.val)
		}
		docText := strings.Join(docs, "\n")
		switch kw.val {
		case "enum":
			nameTok, err := p.expect(tokIdent)
			if err != nil {
				return nil, err
			}
			vals, err := p.parseEnumValues()
			if err != nil {
				return nil, err
			}
			doc.Enums[nameTok.val] = vals
		case "protocol":
			nameTok := p.next()
			if nameTok.kind != tokIdent && nameTok.kind != tokString {
				return nil, fmt.Errorf("line %d: expected protocol name, got %q", nameTok.line, nameTok.val)
			}
			proto, err := p.parseProtocol(nameTok.val, docText, SourceLoc{File: p.path, Line: kw.line})
			if err != nil {
				return nil, err
			}
			if _, exists := doc.Protocols[proto.Name]; !exists {
				doc.ProtocolOrder = append(doc.ProtocolOrder, proto.Name)
			}
			doc.Protocols[proto.Name] = proto
		case "registry":
			nameTok, err := p.expect(tokString)
			if err != nil {
				return nil, err
			}
			m, _, err := p.parseBlockMap()
			if err != nil {
				return nil, err
			}
			if docText == "" {
				docText = m.Get("doc").AsString()
			}
			if _, exists := doc.Registries[nameTok.val]; !exists {
				doc.RegistryOrder = append(doc.RegistryOrder, nameTok.val)
			}
			doc.Registries[nameTok.val] = &Registry{
				ID:     nameTok.val,
				Doc:    docText,
				Source: SourceLoc{File: p.path, Line: kw.line},
				Map:    m,
			}
		case "policy":
			nameTok, err := p.expect(tokString)
			if err != nil {
				return nil, err
			}
			m, _, err := p.parseBlockMap()
			if err != nil {
				return nil, err
			}
			if docText == "" {
				docText = m.Get("doc").AsString()
			}
			if _, exists := doc.Policies[nameTok.val]; !exists {
				doc.PolicyOrder = append(doc.PolicyOrder, nameTok.val)
			}
			doc.Policies[nameTok.val] = &Policy{
				ID:     nameTok.val,
				Doc:    docText,
				Source: SourceLoc{File: p.path, Line: kw.line},
				Map:    m,
			}
		case "model":
			blockStart := kw.start
			if docStart >= 0 {
				blockStart = docStart
			}
			nameTok, err := p.expect(tokString)
			if err != nil {
				return nil, err
			}
			m, blockEnd, err := p.parseBlockMap()
			if err != nil {
				return nil, err
			}
			if docText == "" {
				docText = m.Get("doc").AsString()
			}
			if _, exists := doc.Models[nameTok.val]; !exists {
				doc.ModelOrder = append(doc.ModelOrder, nameTok.val)
			}
			doc.Models[nameTok.val] = &Model{
				ID:        nameTok.val,
				Base:      m.Get("base").AsString(),
				Doc:       docText,
				Source:    SourceLoc{File: p.path, Line: kw.line},
				Protocols: m.Get("protocols").AsStringList(),
				Map:       m,
				Custom:    true,
			}
			if blockStart >= 0 && blockEnd <= len(p.src) && blockEnd > blockStart {
				rawBlk := strings.TrimSpace(p.src[blockStart:blockEnd])
				doc.RawModelBlocks[nameTok.val] = rawBlk
				rawModels = append(rawModels, rawBlk)
			}
		case "import":
			impTok, err := p.expect(tokString)
			if err != nil {
				return nil, err
			}
			if impTok.val != "" {
				doc.Imports = append(doc.Imports, impTok.val)
			}
			if p.peek().kind == tokIdent && p.peek().val == "as" {
				p.next()
				if _, err := p.expect(tokIdent); err != nil {
					return nil, err
				}
			}
		case "constraint":
			cname := ""
			if p.peek().kind == tokIdent || p.peek().kind == tokString {
				cname = p.next().val
			}
			if err := p.skipBalancedBlock(); err != nil {
				return nil, err
			}
			doc.SkippedConstraints = append(doc.SkippedConstraints, SkippedConstraint{
				Name:   cname,
				Source: SourceLoc{File: p.path, Line: kw.line},
			})
		default:
			return nil, fmt.Errorf("line %d: unknown top-level keyword %q", kw.line, kw.val)
		}
	}
	if len(rawModels) > 0 {
		doc.RawModelSection = strings.Join(rawModels, "\n\n")
	}
	return doc, nil
}

func (p *parser) parseEnumValues() ([]string, error) {
	if _, err := p.expect(tokLBrace); err != nil {
		return nil, err
	}
	var vals []string
	for p.peek().kind != tokRBrace && p.peek().kind != tokEOF {
		if p.peek().kind == tokComma || p.peek().kind == tokDoc {
			p.next()
			continue
		}
		t := p.next()
		if t.kind != tokIdent && t.kind != tokString {
			return nil, fmt.Errorf("line %d: expected enum value, got %q", t.line, t.val)
		}
		vals = append(vals, t.val)
	}
	if _, err := p.expect(tokRBrace); err != nil {
		return nil, err
	}
	return vals, nil
}

func (p *parser) parseProtocol(name, docText string, loc SourceLoc) (*Protocol, error) {
	if _, err := p.expect(tokLBrace); err != nil {
		return nil, err
	}
	entries := map[string]*Node{}
	var converts []ConvertBlock

	for p.peek().kind != tokRBrace && p.peek().kind != tokEOF {
		for p.peek().kind == tokDoc || p.peek().kind == tokComma {
			p.next()
		}
		if p.peek().kind == tokRBrace {
			break
		}
		keyTok := p.next()
		if keyTok.kind != tokIdent && keyTok.kind != tokString {
			return nil, fmt.Errorf("line %d: expected protocol member, got %q", keyTok.line, keyTok.val)
		}
		if keyTok.kind == tokIdent && keyTok.val == "convert" && p.peek().kind == tokIdent && p.peek().val == "from" {
			p.next() // consume "from"
			srcTok := p.next()
			if srcTok.kind != tokIdent && srcTok.kind != tokString {
				return nil, fmt.Errorf("line %d: expected source protocol after 'convert from', got %q", srcTok.line, srcTok.val)
			}
			blk, err := p.parseConvertBlock(srcTok.val)
			if err != nil {
				return nil, err
			}
			converts = append(converts, blk)
			continue
		}
		if p.peek().kind == tokLBrace {
			val, _, err := p.parseBlockMap()
			if err != nil {
				return nil, err
			}
			setNestedNode(entries, keyTok.val, keyTok.kind == tokString, val)
			continue
		}
		if _, err := p.expect(tokColon); err != nil {
			return nil, err
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		setNestedNode(entries, keyTok.val, keyTok.kind == tokString, val)
	}
	if _, err := p.expect(tokRBrace); err != nil {
		return nil, err
	}
	if docText == "" {
		if d := entries["doc"]; d != nil {
			docText = d.AsString()
		}
	}
	return &Protocol{
		Name:    name,
		Doc:     docText,
		Source:  loc,
		Map:     entries,
		Convert: converts,
	}, nil
}

func (p *parser) parseConvertBlock(fromProto string) (ConvertBlock, error) {
	if _, err := p.expect(tokLBrace); err != nil {
		return ConvertBlock{}, err
	}
	blk := ConvertBlock{From: fromProto}
	for p.peek().kind != tokRBrace && p.peek().kind != tokEOF {
		for p.peek().kind == tokDoc || p.peek().kind == tokComma {
			p.next()
		}
		if p.peek().kind == tokRBrace {
			break
		}
		kindTok := p.next()
		if kindTok.kind != tokIdent {
			return ConvertBlock{}, fmt.Errorf("line %d: expected convert directive, got %q", kindTok.line, kindTok.val)
		}
		if kindTok.val == "note" && p.peek().kind == tokColon {
			p.next()
			v, err := p.parseValue()
			if err != nil {
				return ConvertBlock{}, err
			}
			blk.Note = v.AsString()
			continue
		}
		entry := ConvertEntry{Kind: kindTok.val}
		srcTok := p.next()
		if srcTok.kind != tokString && srcTok.kind != tokIdent {
			return ConvertBlock{}, fmt.Errorf("line %d: expected source field in convert entry, got %q", srcTok.line, srcTok.val)
		}
		entry.Src = srcTok.val
		if p.peek().kind == tokOp && p.peek().val == "->" {
			p.next()
			dstTok := p.next()
			if dstTok.kind != tokString && dstTok.kind != tokIdent {
				return ConvertBlock{}, fmt.Errorf("line %d: expected target field after '->', got %q", dstTok.line, dstTok.val)
			}
			entry.Dst = dstTok.val
		}
		if p.peek().kind == tokLBrace {
			attrNode, _, err := p.parseBlockMap()
			if err != nil {
				return ConvertBlock{}, err
			}
			entry.Attrs = attrNode.Map()
		}
		blk.Entries = append(blk.Entries, entry)
	}
	if _, err := p.expect(tokRBrace); err != nil {
		return ConvertBlock{}, err
	}
	return blk, nil
}

func (p *parser) skipBalancedBlock() error {
	if _, err := p.expect(tokLBrace); err != nil {
		return err
	}
	depth := 1
	for depth > 0 {
		t := p.next()
		if t.kind == tokEOF {
			return fmt.Errorf("line %d: unterminated block", t.line)
		}
		if t.kind == tokLBrace {
			depth++
		} else if t.kind == tokRBrace {
			depth--
		}
	}
	return nil
}

func (p *parser) parseBlockMap() (*Node, int, error) {
	if _, err := p.expect(tokLBrace); err != nil {
		return nil, 0, err
	}
	entries := map[string]*Node{}
	var rules []RuleEntry

	for p.peek().kind != tokRBrace && p.peek().kind != tokEOF {
		for p.peek().kind == tokDoc || p.peek().kind == tokComma {
			p.next()
		}
		if p.peek().kind == tokRBrace {
			break
		}

		keyTok := p.next()
		if keyTok.kind != tokIdent && keyTok.kind != tokString {
			return nil, 0, fmt.Errorf("line %d: expected key, got %q", keyTok.line, keyTok.val)
		}

		// Conditional rule line: `rule: mandatory, when: any_tools, scope: all_history`
		if keyTok.kind == tokIdent && keyTok.val == "rule" && p.peek().kind == tokColon && p.hasInlineRuleFollowers(keyTok.line) {
			p.next()
			ruleVal, err := p.parseValue()
			if err != nil {
				return nil, 0, err
			}
			bodyMap := map[string]*Node{"rule": ruleVal}
			var matchNode *Node
			for p.peek().kind == tokComma && p.peekAt(1).line == keyTok.line {
				p.next()
				fk := p.next()
				if fk.kind != tokIdent {
					return nil, 0, fmt.Errorf("line %d: expected rule field key, got %q", fk.line, fk.val)
				}
				if _, err := p.expect(tokColon); err != nil {
					return nil, 0, err
				}
				fv, err := p.parseValue()
				if err != nil {
					return nil, 0, err
				}
				bodyMap[fk.val] = fv
				if fk.val == "when" || fk.val == "match" {
					matchNode = fv
				}
			}
			rules = append(rules, RuleEntry{
				Match: matchNode,
				Body:  &Node{T: "map", V: bodyMap},
			})
			continue
		}

		// Nested block: `ident { ... }` or `"key" { ... }`
		if p.peek().kind == tokLBrace {
			val, _, err := p.parseBlockMap()
			if err != nil {
				return nil, 0, err
			}
			setNestedNode(entries, keyTok.val, keyTok.kind == tokString, val)
			continue
		}

		// Key-value statement: `key: value`
		if _, err := p.expect(tokColon); err != nil {
			return nil, 0, err
		}
		val, err := p.parseValue()
		if err != nil {
			return nil, 0, err
		}
		setNestedNode(entries, keyTok.val, keyTok.kind == tokString, val)
	}
	endTok, err := p.expect(tokRBrace)
	if err != nil {
		return nil, 0, err
	}
	if len(rules) > 0 {
		entries["rules"] = &Node{T: "rules", V: rules}
	}
	return &Node{T: "map", V: entries}, endTok.end, nil
}

func (p *parser) hasInlineRuleFollowers(line int) bool {
	for i := 1; i < 12; i++ {
		t := p.peekAt(i)
		if t.kind == tokEOF || t.line != line {
			return false
		}
		if t.kind == tokComma {
			next := p.peekAt(i + 1)
			if next.kind == tokIdent && (next.val == "when" || next.val == "scope" || next.val == "match") {
				return true
			}
		}
	}
	return false
}

func (p *parser) parseValue() (*Node, error) {
	left, err := p.parsePrimary()
	if err != nil {
		return nil, err
	}
	for p.peek().kind == tokOp || (p.peek().kind == tokIdent && p.peek().val == "in") {
		op := p.next().val
		right, err := p.parsePrimary()
		if err != nil {
			return nil, err
		}
		left = &Node{T: "id", V: left.Format() + " " + op + " " + right.Format()}
	}
	return left, nil
}

func (p *parser) parsePrimary() (*Node, error) {
	t := p.peek()
	switch t.kind {
	case tokString:
		p.next()
		return &Node{T: "str", V: t.val}, nil
	case tokMoney:
		p.next()
		clean := strings.ReplaceAll(t.val, "_", "")
		f, err := strconv.ParseFloat(clean, 64)
		if err != nil {
			return nil, fmt.Errorf("line %d: invalid money %q", t.line, t.val)
		}
		return &Node{T: "money", V: f, Cur: "USD"}, nil
	case tokNumber:
		p.next()
		clean := strings.ReplaceAll(t.val, "_", "")
		if next := p.peek(); next.kind == tokIdent && next.line == t.line && isUnitIdent(next.val) {
			p.next()
			f, err := strconv.ParseFloat(clean, 64)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid quantity %q", t.line, t.val)
			}
			return &Node{T: "qty", V: f, Unit: next.val}, nil
		}
		if strings.Contains(clean, ".") {
			f, err := strconv.ParseFloat(clean, 64)
			if err != nil {
				return nil, fmt.Errorf("line %d: invalid float %q", t.line, t.val)
			}
			return &Node{T: "float", V: f}, nil
		}
		iv, err := strconv.ParseInt(clean, 10, 64)
		if err != nil {
			return nil, fmt.Errorf("line %d: invalid int %q", t.line, t.val)
		}
		return &Node{T: "int", V: float64(iv)}, nil
	case tokIdent:
		p.next()
		switch t.val {
		case "true":
			return &Node{T: "bool", V: true}, nil
		case "false":
			return &Node{T: "bool", V: false}, nil
		case "null":
			return &Node{T: "null", V: nil}, nil
		default:
			return &Node{T: "id", V: t.val}, nil
		}
	case tokLBracket:
		p.next()
		var items []*Node
		for p.peek().kind != tokRBracket && p.peek().kind != tokEOF {
			v, err := p.parseValue()
			if err != nil {
				return nil, err
			}
			items = append(items, v)
			if p.peek().kind == tokComma {
				p.next()
			} else {
				break
			}
		}
		if _, err := p.expect(tokRBracket); err != nil {
			return nil, err
		}
		return &Node{T: "list", V: items}, nil
	case tokLBrace:
		n, _, err := p.parseBlockMap()
		return n, err
	case tokLParen:
		p.next()
		v, err := p.parseValue()
		if err != nil {
			return nil, err
		}
		if _, err := p.expect(tokRParen); err != nil {
			return nil, err
		}
		return v, nil
	case tokOp:
		if t.val == "!" {
			p.next()
			v, err := p.parsePrimary()
			if err != nil {
				return nil, err
			}
			return &Node{T: "id", V: "!" + v.Format()}, nil
		}
		return nil, fmt.Errorf("line %d: unexpected operator %q", t.line, t.val)
	default:
		return nil, fmt.Errorf("line %d: unexpected value token %q", t.line, t.val)
	}
}

func isUnitIdent(s string) bool {
	if s == "" || s == "true" || s == "false" || s == "null" || s == "in" {
		return false
	}
	for _, r := range s {
		if !unicode.IsLetter(r) {
			return false
		}
	}
	return true
}

func setNestedNode(dst map[string]*Node, key string, wasQuoted bool, val *Node) {
	if wasQuoted || !strings.Contains(key, ".") || strings.Contains(key, "/") {
		if existing, ok := dst[key]; ok && existing != nil && existing.T == "map" && val != nil && val.T == "map" {
			dst[key] = DeepMergeNode(existing, val)
			return
		}
		dst[key] = val
		return
	}
	parts := strings.Split(key, ".")
	leaf := val
	for i := len(parts) - 1; i >= 1; i-- {
		leaf = &Node{T: "map", V: map[string]*Node{parts[i]: leaf}}
	}
	root := parts[0]
	if existing, ok := dst[root]; ok && existing != nil && existing.T == "map" {
		dst[root] = DeepMergeNode(existing, leaf)
		return
	}
	dst[root] = leaf
}
