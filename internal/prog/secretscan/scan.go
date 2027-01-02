// Package secretscan scans SQL definitions for suspected passwords,
// connection strings, private keys and tokens before a workspace is handed
// to an agent. Findings report only location, region, category and rule id;
// matched literals and surrounding text never leave this package.
//
// Scanning is heuristic only. A clean report never guarantees that a
// definition contains no credentials or other sensitive information.
package secretscan

import (
	"regexp"
	"slices"
	"strings"
	"unicode/utf8"
)

// Rules changes whenever scan coverage or classification changes.
const Rules = "prog_secret_scan_v1"

// Limitation is attached to every report so downstream consumers never treat
// a clean scan as proof of absence.
const Limitation = "heuristic scan only; a clean result does not guarantee the source definition is free of secrets or sensitive values"

// Categories reported in Finding.Category.
const (
	CategoryConnectionString = "connection_string"
	CategoryPassword         = "password"
	CategoryPrivateKey       = "private_key"
	CategoryAPIToken         = "api_token"
	CategorySecretAssignment = "secret_assignment"
)

// Regions reported in Finding.Region.
const (
	RegionCode    = "code"
	RegionString  = "string"
	RegionComment = "comment"
)

// Status values of Report.
const (
	StatusClean            = "clean"
	StatusSuspectedSecrets = "suspected_secrets"
)

const maxFindings = 100

// Options describes dialect quoting rules for accurate region classification.
type Options struct {
	Dialect             string // "sqlserver" or "postgresql"
	QuotedIdentifierOff bool   // T-SQL QUOTED_IDENTIFIER OFF treats "..." as strings
	File                string // defaults to "source.sql"
}

// Finding locates one suspected secret without repeating any source text.
type Finding struct {
	Category string `json:"category"`
	Rule     string `json:"rule"`
	Region   string `json:"region"`
	File     string `json:"file"`
	Line     int    `json:"line"`
	Column   int    `json:"column"`
}

// Report is embedded in context.json, meta.json and future review bundles.
type Report struct {
	Rules          string    `json:"rules"`
	Status         string    `json:"status"`
	ReviewRequired bool      `json:"review_required"`
	Limitation     string    `json:"limitation"`
	Findings       []Finding `json:"findings"`
	Truncated      bool      `json:"truncated,omitempty"`
}

type region struct {
	kind       string
	dollar     bool
	start, end int // byte offsets in the original source
	bodyStart  int // inner content start for strings/comments
	bodyEnd    int // inner content end
}

// Scan inspects a SQL definition and returns a deterministic, non-leaking
// report of suspected credentials.
func Scan(sql string, opts Options) Report {
	file := opts.File
	if file == "" {
		file = "source.sql"
	}
	r := Report{
		Rules:      Rules,
		Status:     StatusClean,
		Limitation: Limitation,
		Findings:   []Finding{},
	}
	if sql == "" {
		return r
	}
	loc := newLocator(sql)
	var findings []Finding
	add := func(category, rule, reg string, offset int) {
		line, col := loc.at(offset)
		findings = append(findings, Finding{
			Category: category,
			Rule:     rule,
			Region:   reg,
			File:     file,
			Line:     line,
			Column:   col,
		})
	}
	scanPass(sql, 0, opts.Dialect == "postgresql", opts.QuotedIdentifierOff, 0, add)

	slices.SortFunc(findings, func(a, b Finding) int {
		if a.Line != b.Line {
			return a.Line - b.Line
		}
		if a.Column != b.Column {
			return a.Column - b.Column
		}
		if a.Category != b.Category {
			return strings.Compare(a.Category, b.Category)
		}
		if a.Rule != b.Rule {
			return strings.Compare(a.Rule, b.Rule)
		}
		return strings.Compare(a.Region, b.Region)
	})
	// A dollar-quoted body and its inner SQL can report the same match.
	// Code and comment sort before the outer string, so keep their region.
	findings = slices.CompactFunc(findings, func(a, b Finding) bool {
		return a.Line == b.Line && a.Column == b.Column && a.Category == b.Category && a.Rule == b.Rule
	})
	if len(findings) > maxFindings {
		findings = findings[:maxFindings]
		r.Truncated = true
	}
	if len(findings) > 0 {
		r.Status = StatusSuspectedSecrets
		r.ReviewRequired = true
		r.Findings = findings
	}
	return r
}

func scanPass(sql string, base int, pg, quotedIdentOff bool, depth int, add func(string, string, string, int)) {
	regions := splitRegions(sql, pg, quotedIdentOff)
	for _, reg := range regions {
		if reg.kind == RegionCode {
			continue
		}
		text := sql[reg.bodyStart:reg.bodyEnd]
		// Dollar quotes can delimit plain data as well as SQL. Inspect the
		// literal itself before looking for nested strings and SQL clauses.
		covered := scanTextRegion(text, base+reg.bodyStart, reg.kind, add)
		scanTextAssignments(text, base+reg.bodyStart, reg.kind, covered, add)
		if reg.dollar && depth < 2 {
			scanPass(text, base+reg.bodyStart, pg, quotedIdentOff, depth+1, add)
		}
	}
	scanSQLClauses(sql, base, regions, add)
}

type byteSpan struct{ start, end int }

func overlaps(spans []byteSpan, s, e int) bool {
	for _, sp := range spans {
		if s < sp.end && e > sp.start {
			return true
		}
	}
	return false
}

var (
	reURLCred = regexp.MustCompile(`(?i)\b(?:sqlserver|postgres|postgresql|mysql|mariadb|dm\+tls|dm|oracle|mongodb\+srv|mongodb|redis|rediss|amqp|amqps|https?|s?ftp)://([^\s'"` + "`" + `;,<>:@/]+):([^\s'"` + "`" + `;,<>@/]+)@[^\s'"` + "`" + `;,<>]+`)
	reJDBC    = regexp.MustCompile(`(?i)\bjdbc:[a-z0-9_+:-]+://[^\s'"` + "`" + `]+`)
	reJDBCPwd = regexp.MustCompile(`(?i)(?:[;?&]|^)(?:password|pwd)=([^;\s&'"` + "`" + `]+)`)

	reConnIndicator = regexp.MustCompile(`(?i)\b(?:server|data\s+source|host|hostaddr|driver|provider|uid|user\s+id|initial\s+catalog|database)\s*=`)
	reConnPassword  = regexp.MustCompile(`(?i)\b(?:password|pwd|passwd)\s*=\s*([^;\s'"]{2,})`)

	rePEMKey      = regexp.MustCompile(`-----BEGIN (?:[A-Z0-9 ]+ )?PRIVATE KEY-----|-----BEGIN PGP PRIVATE KEY BLOCK-----`)
	reAWSKey      = regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`)
	reGitHubToken = regexp.MustCompile(`\b(?:gh[pousr]_[A-Za-z0-9]{20,}|github_pat_[A-Za-z0-9_]{20,})\b`)
	reProvToken   = regexp.MustCompile(`\b(?:sk_live|sk_test|rk_live|xox[baprs])[_-][A-Za-z0-9_-]{12,}\b|\bAIza[0-9A-Za-z_-]{35}\b`)
	reJWT         = regexp.MustCompile(`\beyJ[A-Za-z0-9_-]{10,}\.eyJ[A-Za-z0-9_-]{10,}\.[A-Za-z0-9_-]{10,}\b`)
	reAuthHeader  = regexp.MustCompile(`(?i)\bAuthorization\s*[:=]\s*(?:Bearer|Basic)\s+([A-Za-z0-9._+/=-]{8,})`)
	reBearerOnly  = regexp.MustCompile(`(?i)\bBearer\s+([A-Za-z0-9._-]{20,})`)

	// Key-value assignments inside strings or comments (JSON, YAML, INI, notes).
	reTextPwdKV    = regexp.MustCompile(`(?i)(?:^|[\s{,;"'(])["']?([a-z0-9_.-]*(?:password|passwd|passphrase|(?:^|_)pwd|(?:^|_)pass))["']?\s*[:=]\s*(?:"([^"\r\n]{4,})"|'([^'\r\n]{4,})'|([^\s"';,}{)\]]{4,}))`)
	reTextSecretKV = regexp.MustCompile(`(?i)(?:^|[\s{,;"'(])["']?([a-z0-9_.-]*(?:client_secret|app_secret|api_secret|secret_key|secret|api_key|apikey|access_key|private_key|signing_key|encryption_key|hmac_key|master_key|auth_token|access_token|refresh_token|bearer_token|api_token))["']?\s*[:=]\s*(?:"([^"\r\n]{8,})"|'([^'\r\n]{8,})'|([^\s"';,}{)\]]{8,}))`)
)

func scanTextRegion(text string, base int, reg string, add func(string, string, string, int)) []byteSpan {
	var covered []byteSpan
	for _, m := range reURLCred.FindAllStringSubmatchIndex(text, -1) {
		pass := text[m[4]:m[5]]
		if isPlaceholder(pass) {
			continue
		}
		add(CategoryConnectionString, "dsn_url_credentials", reg, base+m[0])
		covered = append(covered, byteSpan{m[0], m[1]})
	}
	for _, m := range reJDBC.FindAllStringIndex(text, -1) {
		if overlaps(covered, m[0], m[1]) {
			continue
		}
		if pm := reJDBCPwd.FindStringSubmatchIndex(text[m[0]:m[1]]); pm != nil && !isPlaceholder(text[m[0]+pm[2]:m[0]+pm[3]]) {
			add(CategoryConnectionString, "jdbc_connection_string", reg, base+m[0])
			covered = append(covered, byteSpan{m[0], m[1]})
		}
	}
	if reConnIndicator.MatchString(text) {
		for _, m := range reConnPassword.FindAllStringSubmatchIndex(text, -1) {
			if overlaps(covered, m[0], m[1]) {
				continue
			}
			if isPlaceholder(text[m[2]:m[3]]) {
				continue
			}
			add(CategoryConnectionString, "kv_connection_string", reg, base+m[0])
			covered = append(covered, byteSpan{m[0], m[1]})
		}
	}
	for _, m := range rePEMKey.FindAllStringIndex(text, -1) {
		add(CategoryPrivateKey, "pem_private_key", reg, base+m[0])
		covered = append(covered, byteSpan{m[0], m[1]})
	}
	for _, r := range []struct {
		rule string
		re   *regexp.Regexp
	}{
		{"aws_access_key", reAWSKey},
		{"github_token", reGitHubToken},
		{"provider_token", reProvToken},
		{"jwt_token", reJWT},
	} {
		for _, m := range r.re.FindAllStringIndex(text, -1) {
			if overlaps(covered, m[0], m[1]) {
				continue
			}
			add(CategoryAPIToken, r.rule, reg, base+m[0])
			covered = append(covered, byteSpan{m[0], m[1]})
		}
	}
	for _, m := range reAuthHeader.FindAllStringSubmatchIndex(text, -1) {
		if overlaps(covered, m[0], m[1]) || isPlaceholder(text[m[2]:m[3]]) {
			continue
		}
		add(CategoryAPIToken, "auth_header_token", reg, base+m[0])
		covered = append(covered, byteSpan{m[0], m[1]})
	}
	for _, m := range reBearerOnly.FindAllStringSubmatchIndex(text, -1) {
		if overlaps(covered, m[0], m[1]) || isPlaceholder(text[m[2]:m[3]]) {
			continue
		}
		add(CategoryAPIToken, "bearer_token", reg, base+m[0])
		covered = append(covered, byteSpan{m[0], m[1]})
	}
	return covered
}

func scanTextAssignments(text string, base int, reg string, covered []byteSpan, add func(string, string, string, int)) {
	check := func(re *regexp.Regexp, category, rule string, minLen int) {
		for _, m := range re.FindAllStringSubmatchIndex(text, -1) {
			keyStart := m[2]
			if overlaps(covered, keyStart, m[1]) {
				continue
			}
			key := strings.ToLower(text[m[2]:m[3]])
			if isSafeKeyName(key) {
				continue
			}
			val := firstCapture(text, m[4:])
			if len(val) < minLen || isPlaceholder(val) {
				continue
			}
			add(category, rule, reg, base+keyStart)
			covered = append(covered, byteSpan{keyStart, m[1]})
		}
	}
	check(reTextPwdKV, CategoryPassword, "password_assignment", 4)
	check(reTextSecretKV, CategorySecretAssignment, "secret_assignment", 8)
}

func firstCapture(text string, idx []int) string {
	for i := 0; i+1 < len(idx); i += 2 {
		if idx[i] >= 0 && idx[i+1] >= 0 {
			return text[idx[i]:idx[i+1]]
		}
	}
	return ""
}

// SQL code-level patterns spanning code tokens and an adjacent string literal.
type sqlTok struct {
	kind       string // "word", "string", "op"
	text       string // upper-cased word or raw operator; string keeps unquoted body
	start, end int
}

func scanSQLClauses(sql string, base int, regions []region, add func(string, string, string, int)) {
	toks := codeTokens(sql, regions)
	for i := 0; i < len(toks); i++ {
		t := toks[i]
		if t.kind != "word" {
			continue
		}
		// Credential clauses: WITH PASSWORD = '...', BY PASSWORD = '...',
		// IDENTIFIED BY '...', WITH SECRET = '...'
		if (t.text == "PASSWORD" || t.text == "SECRET") && i > 0 && (toks[i-1].text == "WITH" || toks[i-1].text == "BY") {
			j := i + 1
			if j < len(toks) && toks[j].kind == "op" && (toks[j].text == "=" || toks[j].text == ":=") {
				j++
			}
			if j < len(toks) && toks[j].kind == "string" && !isPlaceholder(toks[j].text) && len(toks[j].text) >= 1 {
				cat := CategoryPassword
				if t.text == "SECRET" {
					cat = CategorySecretAssignment
				}
				add(cat, "sql_credential_clause", RegionCode, base+t.start)
				i = j
				continue
			}
		}
		if t.text == "IDENTIFIED" && i+2 < len(toks) && toks[i+1].text == "BY" && toks[i+2].kind == "string" && !isPlaceholder(toks[i+2].text) {
			add(CategoryPassword, "sql_credential_clause", RegionCode, base+t.start)
			i += 2
			continue
		}

		// Variable/column/parameter assignment:
		//   @db_password = '...', v_secret := '...', DECLARE @pwd varchar(64) = '...'
		name := strings.ToLower(strings.TrimLeft(t.text, "@"))
		cat, rule, minLen := classifyIdentifier(name)
		if cat == "" {
			continue
		}
		// Walk forward over an optional type declaration (e.g. DECLARE @pwd nvarchar(128) = '...')
		j := i + 1
		if j < len(toks) && toks[j].kind == "word" && looksLikeType(toks[j].text) {
			j++
			if j < len(toks) && toks[j].kind == "op" && toks[j].text == "(" {
				depth := 1
				for j++; j < len(toks) && depth > 0; j++ {
					if toks[j].kind == "op" && toks[j].text == "(" {
						depth++
					} else if toks[j].kind == "op" && toks[j].text == ")" {
						depth--
					}
				}
			}
		}
		if j < len(toks) && (toks[j].kind == "op" && (toks[j].text == "=" || toks[j].text == ":=") || toks[j].kind == "word" && toks[j].text == "DEFAULT") {
			j++
			if j < len(toks) && toks[j].kind == "string" && len(toks[j].text) >= minLen && !isPlaceholder(toks[j].text) {
				add(cat, rule, RegionCode, base+t.start)
				i = j
			}
		}
	}
}

func codeTokens(sql string, regions []region) []sqlTok {
	var out []sqlTok
	for _, reg := range regions {
		switch reg.kind {
		case RegionString:
			body := sql[reg.bodyStart:reg.bodyEnd]
			out = append(out, sqlTok{kind: "string", text: body, start: reg.start, end: reg.end})
		case RegionCode:
			s := sql[reg.start:reg.end]
			for pos := 0; pos < len(s); {
				b := s[pos]
				if b == ' ' || b == '\t' || b == '\r' || b == '\n' {
					pos++
					continue
				}
				if b == ':' && pos+1 < len(s) && s[pos+1] == '=' {
					out = append(out, sqlTok{kind: "op", text: ":=", start: reg.start + pos, end: reg.start + pos + 2})
					pos += 2
					continue
				}
				if b == '=' || b == '(' || b == ')' || b == ',' || b == ';' {
					out = append(out, sqlTok{kind: "op", text: string(b), start: reg.start + pos, end: reg.start + pos + 1})
					pos++
					continue
				}
				if isIdentStart(b) {
					end := pos + 1
					for end < len(s) && isIdentPart(s[end]) {
						end++
					}
					out = append(out, sqlTok{kind: "word", text: strings.ToUpper(s[pos:end]), start: reg.start + pos, end: reg.start + end})
					pos = end
					continue
				}
				_, w := utf8.DecodeRuneInString(s[pos:])
				pos += max(w, 1)
			}
		}
	}
	return out
}

func isIdentStart(b byte) bool {
	return b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b == '_' || b == '@'
}

func isIdentPart(b byte) bool {
	return isIdentStart(b) || b >= '0' && b <= '9' || b == '$'
}

func looksLikeType(w string) bool {
	switch w {
	case "VARCHAR", "NVARCHAR", "VARCHAR2", "CHAR", "NCHAR", "TEXT", "SYSNAME", "CLOB", "CHARACTER", "VARYING":
		return true
	}
	return false
}

func classifyIdentifier(name string) (category, rule string, minLen int) {
	if isSafeKeyName(name) {
		return "", "", 0
	}
	switch {
	case strings.Contains(name, "password"), strings.Contains(name, "passwd"), strings.Contains(name, "passphrase"),
		name == "pwd", strings.HasSuffix(name, "_pwd"), strings.HasPrefix(name, "pwd_"),
		strings.HasSuffix(name, "_pass"), name == "dbpass":
		return CategoryPassword, "password_assignment", 4
	case strings.Contains(name, "secret"), strings.Contains(name, "api_key"), strings.Contains(name, "apikey"),
		strings.Contains(name, "access_key"), strings.Contains(name, "private_key"), strings.Contains(name, "signing_key"),
		strings.Contains(name, "encryption_key"), strings.Contains(name, "hmac_key"), strings.Contains(name, "master_key"),
		strings.Contains(name, "auth_token"), strings.Contains(name, "access_token"), strings.Contains(name, "refresh_token"),
		strings.Contains(name, "bearer_token"), strings.Contains(name, "api_token"):
		return CategorySecretAssignment, "secret_assignment", 8
	}
	return "", "", 0
}

func isSafeKeyName(name string) bool {
	for _, suffix := range []string{
		"_policy", "_expired", "_expiry", "_length", "_len", "_min", "_max", "_count",
		"_status", "_state", "_flag", "_enabled", "_required", "_type", "_mode", "_format",
		"_column", "_field", "_name", "_label", "_msg", "_message", "_error", "_hint",
	} {
		if strings.HasSuffix(name, suffix) {
			return true
		}
	}
	for _, prefix := range []string{"has_", "is_", "check_", "primary_", "foreign_", "surrogate_", "sort_", "partition_"} {
		if strings.HasPrefix(name, prefix) {
			return true
		}
	}
	return false
}

func isPlaceholder(val string) bool {
	v := strings.TrimSpace(val)
	if v == "" {
		return true
	}
	lower := strings.ToLower(v)
	switch lower {
	case "null", "none", "true", "false", "yes", "no", "redacted", "changeme_placeholder", "placeholder", "n/a":
		return true
	}
	if strings.Trim(v, "*xX.-_?") == "" {
		return true
	}
	if strings.HasPrefix(v, "<") && strings.HasSuffix(v, ">") ||
		strings.HasPrefix(v, "${") && strings.HasSuffix(v, "}") ||
		strings.HasPrefix(v, "{{") && strings.HasSuffix(v, "}}") ||
		strings.HasPrefix(v, "@") || strings.HasPrefix(v, "$") && !strings.Contains(v, " ") && len(v) < 32 {
		return true
	}
	return false
}

// splitRegions partitions SQL into code, string and comment regions without
// rejecting invalid syntax so malformed definitions are still scanned.
func splitRegions(s string, pg, quotedIdentOff bool) []region {
	var out []region
	codeStart := 0
	flushCode := func(end int) {
		if end > codeStart {
			out = append(out, region{kind: RegionCode, start: codeStart, end: end, bodyStart: codeStart, bodyEnd: end})
		}
	}
	i := 0
	for i < len(s) {
		rest := s[i:]
		switch {
		case strings.HasPrefix(rest, "--"):
			flushCode(i)
			end := i + 2
			if n := strings.IndexAny(s[end:], "\r\n"); n >= 0 {
				end += n
			} else {
				end = len(s)
			}
			out = append(out, region{kind: RegionComment, start: i, end: end, bodyStart: i + 2, bodyEnd: end})
			i, codeStart = end, end
		case strings.HasPrefix(rest, "/*"):
			flushCode(i)
			end := scanBlockComment(s, i)
			bodyEnd := end
			if end >= i+4 && s[end-2:end] == "*/" {
				bodyEnd = end - 2
			}
			out = append(out, region{kind: RegionComment, start: i, end: end, bodyStart: i + 2, bodyEnd: bodyEnd})
			i, codeStart = end, end
		case rest[0] == '\'':
			flushCode(i)
			end, bodyEnd := scanQuoted(s, i, '\'', false)
			out = append(out, region{kind: RegionString, start: i, end: end, bodyStart: i + 1, bodyEnd: bodyEnd})
			i, codeStart = end, end
		case (rest[0] == 'N' || rest[0] == 'n') && len(rest) > 1 && rest[1] == '\'':
			flushCode(i)
			end, bodyEnd := scanQuoted(s, i+1, '\'', false)
			out = append(out, region{kind: RegionString, start: i, end: end, bodyStart: i + 2, bodyEnd: bodyEnd})
			i, codeStart = end, end
		case pg && (rest[0] == 'E' || rest[0] == 'e') && len(rest) > 1 && rest[1] == '\'':
			flushCode(i)
			end, bodyEnd := scanQuoted(s, i+1, '\'', true)
			out = append(out, region{kind: RegionString, start: i, end: end, bodyStart: i + 2, bodyEnd: bodyEnd})
			i, codeStart = end, end
		case !pg && quotedIdentOff && rest[0] == '"':
			flushCode(i)
			end, bodyEnd := scanQuoted(s, i, '"', false)
			out = append(out, region{kind: RegionString, start: i, end: end, bodyStart: i + 1, bodyEnd: bodyEnd})
			i, codeStart = end, end
		case pg && rest[0] == '$':
			if tagLen := dollarTagLen(rest); tagLen > 0 {
				flushCode(i)
				tag := rest[:tagLen]
				bodyStart := i + tagLen
				end := len(s)
				bodyEnd := len(s)
				if idx := strings.Index(s[bodyStart:], tag); idx >= 0 {
					bodyEnd = bodyStart + idx
					end = bodyEnd + tagLen
				}
				out = append(out, region{kind: RegionString, dollar: true, start: i, end: end, bodyStart: bodyStart, bodyEnd: bodyEnd})
				i, codeStart = end, end
				continue
			}
			i++
		default:
			i++
		}
	}
	flushCode(len(s))
	return out
}

func scanBlockComment(s string, start int) int {
	depth := 1
	i := start + 2
	for i < len(s) && depth > 0 {
		if strings.HasPrefix(s[i:], "/*") {
			depth++
			i += 2
		} else if strings.HasPrefix(s[i:], "*/") {
			depth--
			i += 2
		} else {
			i++
		}
	}
	return i
}

func scanQuoted(s string, start int, quote byte, backslash bool) (end, bodyEnd int) {
	i := start + 1
	for i < len(s) {
		if backslash && s[i] == '\\' && i+1 < len(s) {
			i += 2
			continue
		}
		if s[i] == quote {
			if i+1 < len(s) && s[i+1] == quote {
				i += 2
				continue
			}
			return i + 1, i
		}
		i++
	}
	return len(s), len(s)
}

func dollarTagLen(rest string) int {
	if len(rest) < 2 || rest[0] != '$' {
		return 0
	}
	if rest[1] == '$' {
		return 2
	}
	if !(rest[1] == '_' || rest[1] >= 'a' && rest[1] <= 'z' || rest[1] >= 'A' && rest[1] <= 'Z') {
		return 0
	}
	for i := 2; i < len(rest); i++ {
		b := rest[i]
		if b == '$' {
			return i + 1
		}
		if !(b == '_' || b >= 'a' && b <= 'z' || b >= 'A' && b <= 'Z' || b >= '0' && b <= '9') {
			return 0
		}
	}
	return 0
}

type locator struct {
	sql   string
	lines []int // byte offset of the start of each 1-based line
}

func newLocator(s string) locator {
	lines := []int{0}
	for i := 0; i < len(s); i++ {
		if s[i] == '\n' {
			lines = append(lines, i+1)
		}
	}
	return locator{sql: s, lines: lines}
}

func (l locator) at(offset int) (line, col int) {
	if offset < 0 {
		offset = 0
	}
	if offset > len(l.sql) {
		offset = len(l.sql)
	}
	idx, _ := slices.BinarySearch(l.lines, offset)
	if idx == len(l.lines) || l.lines[idx] > offset {
		idx--
	}
	start := l.lines[idx]
	return idx + 1, utf8.RuneCountInString(l.sql[start:offset]) + 1
}
