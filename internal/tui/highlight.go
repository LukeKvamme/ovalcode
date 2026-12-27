package tui

import (
	"strings"
	"unicode"
	"unicode/utf8"

	"charm.land/lipgloss/v2"
)

type langSpec struct {
	lineComment string
	altComment  string // e.g. "#" for bash/python, "--" for SQL, "%%" for mermaid
	blockOpen   string
	blockClose  string
	keywords    map[string]bool
	builtins    map[string]bool
	backtickStr bool
	singleStr   bool
	keyValue    bool // JSON / YAML / TOML key highlighting
}

var langRegistry = map[string]langSpec{
	"go": {
		lineComment: "//", blockOpen: "/*", blockClose: "*/",
		backtickStr: true, singleStr: true,
		keywords: wordSet("break case chan const continue default defer else fallthrough for func go goto if import interface map package range return select struct switch type var"),
		builtins: wordSet("true false nil iota bool byte complex64 complex128 error float32 float64 int int8 int16 int32 int64 rune string uint uint8 uint16 uint32 uint64 uintptr any comparable append cap clear close copy delete len make max min new panic print println real recover"),
	},
	"gdscript": {
		lineComment: "#", singleStr: true,
		keywords: wordSet("and as assert await break breakpoint class class_name const continue elif else enum extends for func if in is match not or pass preload return self signal static super trait var void while yield"),
		builtins: wordSet("true false null PI TAU INF NAN int float bool String Vector2 Vector2i Vector3 Vector3i Color Node Node2D Node3D Control CharacterBody2D CharacterBody3D Resource PackedScene Array Dictionary Signal Callable print push_error push_warning"),
	},
	"python": {
		lineComment: "#", singleStr: true,
		keywords: wordSet("and as assert async await break class continue def del elif else except finally for from global if import in is lambda nonlocal not or pass raise return try while with yield match case"),
		builtins: wordSet("True False None int float str bool list dict set tuple bytes len range print open super self cls type isinstance Exception ValueError TypeError KeyError"),
	},
	"js": {
		lineComment: "//", blockOpen: "/*", blockClose: "*/",
		backtickStr: true, singleStr: true,
		keywords: wordSet("async await break case catch class const continue debugger default delete do else enum export extends finally for from function if implements import in instanceof interface let new of package private protected public readonly return static super switch this throw try type typeof var void while with yield"),
		builtins: wordSet("true false null undefined NaN Infinity console Promise Array Object Map Set Error String Number Boolean RegExp Date JSON Math window document globalThis any unknown never"),
	},
	"bash": {
		lineComment: "#", backtickStr: true, singleStr: true,
		keywords: wordSet("if then else elif fi for while until do done case esac in function select time local export readonly unset return exit break continue shift trap eval exec source set"),
		builtins: wordSet("echo printf cd pwd ls cp mv rm mkdir rmdir cat grep rg sed awk find xargs sort uniq head tail cut tr wc chmod chown curl wget git go make docker bwrap sudo env test true false"),
	},
	"rust": {
		lineComment: "//", blockOpen: "/*", blockClose: "*/",
		keywords: wordSet("as async await break const continue crate dyn else enum extern fn for if impl in let loop match mod move mut pub ref return self Self static struct super trait type unsafe use where while"),
		builtins: wordSet("true false Some None Ok Err Option Result Vec String str Box Arc Rc Mutex HashMap HashSet bool char i8 i16 i32 i64 i128 isize u8 u16 u32 u64 u128 usize f32 f64"),
	},
	"c": {
		lineComment: "//", blockOpen: "/*", blockClose: "*/", singleStr: true,
		keywords: wordSet("auto break case class const constexpr continue default delete do double else enum explicit extern float for friend goto if inline int long mutable namespace new noexcept nullptr operator override private protected public register return short signed sizeof static struct switch template this throw try typedef typename union unsigned using virtual void volatile while"),
		builtins: wordSet("true false NULL size_t int8_t int16_t int32_t int64_t uint8_t uint16_t uint32_t uint64_t bool string vector map std printf fprintf malloc free"),
	},
	"sql": {
		lineComment: "--", blockOpen: "/*", blockClose: "*/", singleStr: true,
		keywords: wordSet("SELECT FROM WHERE JOIN LEFT RIGHT INNER OUTER FULL ON GROUP BY ORDER ASC DESC HAVING LIMIT OFFSET INSERT INTO VALUES UPDATE SET DELETE CREATE ALTER DROP TABLE INDEX VIEW TRIGGER PRIMARY KEY FOREIGN REFERENCES NOT NULL UNIQUE DEFAULT CHECK CONSTRAINT AS AND OR IN IS LIKE BETWEEN EXISTS UNION ALL DISTINCT CASE WHEN THEN ELSE END BEGIN COMMIT ROLLBACK WITH RECURSIVE"),
		builtins: wordSet("INT INTEGER BIGINT SMALLINT TEXT VARCHAR CHAR BOOLEAN BOOL FLOAT DOUBLE REAL NUMERIC DECIMAL DATE TIME TIMESTAMP JSON JSONB UUID COUNT SUM AVG MIN MAX COALESCE"),
	},
	"json": {
		lineComment: "//", keyValue: true,
		builtins: wordSet("true false null"),
	},
	"yaml": {
		lineComment: "#", singleStr: true, keyValue: true,
		builtins: wordSet("true false null yes no on off"),
	},
	"toml": {
		lineComment: "#", singleStr: true, keyValue: true,
		builtins: wordSet("true false"),
	},
	"mermaid": {
		lineComment: "%%", singleStr: true,
		keywords: wordSet("graph flowchart sequenceDiagram stateDiagram stateDiagram-v2 classDiagram erDiagram gantt pie subgraph end participant actor Note over left right of loop alt else opt par and rect activate deactivate style classDef class linkStyle direction TD TB LR RL BT"),
	},
}

var langAliases = map[string]string{
	"golang":     "go",
	"gd":         "gdscript",
	"py":         "python",
	"py3":        "python",
	"javascript": "js",
	"ts":         "js",
	"typescript": "js",
	"jsx":        "js",
	"tsx":        "js",
	"sh":         "bash",
	"zsh":        "bash",
	"shell":      "bash",
	"console":    "bash",
	"rs":         "rust",
	"cpp":        "c",
	"c++":        "c",
	"cc":         "c",
	"cxx":        "c",
	"h":          "c",
	"hpp":        "c",
	"jsonc":      "json",
	"yml":        "yaml",
	"psql":       "sql",
	"sqlite":     "sql",
	"postgres":   "sql",
	"postgresql": "sql",
	"patch":      "diff",
}

var genericLangSpec = langSpec{
	lineComment: "//",
	altComment:  "#",
	blockOpen:   "/*",
	blockClose:  "*/",
	singleStr:   true,
	keywords:    wordSet("if else elif then fi for while do done switch case default break continue return func function def class struct interface type enum const var let import export from package module public private protected static async await try catch finally throw new nil null none true false"),
}

func wordSet(words string) map[string]bool {
	fields := strings.Fields(words)
	m := make(map[string]bool, len(fields))
	for _, f := range fields {
		m[f] = true
	}
	return m
}

func resolveLangSpec(lang string) (string, langSpec) {
	k := strings.ToLower(strings.TrimSpace(lang))
	if mapped, ok := langAliases[k]; ok {
		k = mapped
	}
	if spec, ok := langRegistry[k]; ok {
		return k, spec
	}
	return k, genericLangSpec
}

// highlightCode tokenizes code lines using semantic theme.syn* / theme.diff* styles.
func highlightCode(code, lang string, th theme) []string {
	lines := strings.Split(strings.ReplaceAll(strings.TrimRight(code, "\n"), "\r\n", "\n"), "\n")
	normLang, spec := resolveLangSpec(lang)

	if normLang == "diff" {
		out := make([]string, len(lines))
		for i, l := range lines {
			switch {
			case strings.HasPrefix(l, "diff --git"), strings.HasPrefix(l, "+++"), strings.HasPrefix(l, "---"):
				out[i] = th.diffHdr.Render(l)
			case strings.HasPrefix(l, "@@"):
				out[i] = th.diffHunk.Render(l)
			case strings.HasPrefix(l, "+"):
				out[i] = th.diffAdd.Render(l)
			case strings.HasPrefix(l, "-"):
				out[i] = th.diffDel.Render(l)
			default:
				out[i] = th.diffCtx.Render(l)
			}
		}
		return out
	}

	out := make([]string, len(lines))
	inBlockComment := false
	for i, line := range lines {
		out[i], inBlockComment = highlightLine(line, normLang, spec, th, inBlockComment)
	}
	return out
}

func highlightLine(line, normLang string, spec langSpec, th theme, inBlockComment bool) (string, bool) {
	if line == "" {
		return "", inBlockComment
	}

	var b strings.Builder
	b.Grow(len(line) * 2)
	n := len(line)
	i := 0

	// YAML/TOML leading key highlighting (`key: value` or `key = value` or `[section]`).
	if !inBlockComment && spec.keyValue && (normLang == "yaml" || normLang == "toml") {
		trimmed := strings.TrimLeft(line, " \t")
		leadLen := len(line) - len(trimmed)
		if normLang == "toml" && strings.HasPrefix(trimmed, "[") && strings.Contains(trimmed, "]") {
			return line[:leadLen] + th.synKeyword.Render(trimmed), false
		}
		sep := ":"
		if normLang == "toml" {
			sep = "="
		}
		if !strings.HasPrefix(trimmed, "#") && !strings.HasPrefix(trimmed, "-") {
			if idx := strings.Index(trimmed, sep); idx > 0 {
				keyPart := trimmed[:idx]
				if !strings.ContainsAny(keyPart, `"' `) || strings.HasPrefix(keyPart, `"`) {
					b.WriteString(line[:leadLen])
					b.WriteString(th.synKey.Render(keyPart))
					b.WriteString(th.synPunctuation.Render(sep))
					rest, nextBC := highlightLine(trimmed[idx+1:], "", spec, th, false)
					b.WriteString(rest)
					return b.String(), nextBC
				}
			}
		}
	}

	for i < n {
		// Continue multi-line block comment.
		if inBlockComment {
			if spec.blockClose != "" {
				if idx := strings.Index(line[i:], spec.blockClose); idx >= 0 {
					end := i + idx + len(spec.blockClose)
					b.WriteString(th.synComment.Render(line[i:end]))
					i = end
					inBlockComment = false
					continue
				}
			}
			b.WriteString(th.synComment.Render(line[i:]))
			return b.String(), true
		}

		// Line comment.
		if spec.lineComment != "" && strings.HasPrefix(line[i:], spec.lineComment) {
			b.WriteString(th.synComment.Render(line[i:]))
			return b.String(), false
		}
		if spec.altComment != "" && strings.HasPrefix(line[i:], spec.altComment) {
			b.WriteString(th.synComment.Render(line[i:]))
			return b.String(), false
		}

		// Block comment open.
		if spec.blockOpen != "" && strings.HasPrefix(line[i:], spec.blockOpen) {
			afterOpen := i + len(spec.blockOpen)
			if idx := strings.Index(line[afterOpen:], spec.blockClose); idx >= 0 {
				end := afterOpen + idx + len(spec.blockClose)
				b.WriteString(th.synComment.Render(line[i:end]))
				i = end
				continue
			}
			b.WriteString(th.synComment.Render(line[i:]))
			return b.String(), true
		}

		ch := line[i]

		// String literals (`"`, `'`, `` ` ``).
		if ch == '"' || (ch == '\'' && spec.singleStr) || (ch == '`' && spec.backtickStr) {
			end := scanStringLiteral(line, i, ch)
			tok := line[i:end]
			// JSON object key detection: `"key":`
			if normLang == "json" && ch == '"' {
				rest := strings.TrimLeft(line[end:], " \t")
				if strings.HasPrefix(rest, ":") {
					b.WriteString(th.synKey.Render(tok))
					i = end
					continue
				}
			}
			b.WriteString(th.synString.Render(tok))
			i = end
			continue
		}

		// Bash / environment variables (`$VAR`, `${VAR}`).
		if normLang == "bash" && ch == '$' && i+1 < n {
			end := i + 1
			if line[end] == '{' {
				for end < n && line[end] != '}' {
					end++
				}
				if end < n {
					end++
				}
			} else {
				for end < n && isIdentContinue(line[end]) {
					end++
				}
			}
			b.WriteString(th.synKey.Render(line[i:end]))
			i = end
			continue
		}

		// Numbers (decimal, hex, float, underscore-separated).
		if ch >= '0' && ch <= '9' && (i == 0 || !isIdentContinue(line[i-1])) {
			end := i + 1
			for end < n && (isNumberPart(line[end])) {
				end++
			}
			b.WriteString(th.synNumber.Render(line[i:end]))
			i = end
			continue
		}

		// Identifiers, keywords, types, and function calls.
		if isIdentStart(ch) {
			end := i + 1
			for end < n && isIdentContinue(line[end]) {
				end++
			}
			word := line[i:end]
			lookup := word
			if normLang == "sql" {
				lookup = strings.ToUpper(word)
			}

			var st lipgloss.Style
			styled := false
			switch {
			case spec.keywords[lookup]:
				st, styled = th.synKeyword, true
			case spec.builtins[lookup]:
				st, styled = th.synType, true
			case end < n && line[end] == '(':
				st, styled = th.synFunc, true
			case len(word) > 1 && word[0] >= 'A' && word[0] <= 'Z' && hasLower(word):
				st, styled = th.synType, true
			}
			if styled {
				b.WriteString(st.Render(word))
			} else {
				b.WriteString(word)
			}
			i = end
			continue
		}

		// Mermaid arrows & operators.
		if strings.ContainsRune("+-*/=<>!&|^~:?%", rune(ch)) {
			end := i + 1
			for end < n && strings.ContainsRune("+-*/=<>!&|^~:?%", rune(line[end])) &&
				!(spec.lineComment != "" && strings.HasPrefix(line[end:], spec.lineComment)) {
				end++
			}
			b.WriteString(th.synOperator.Render(line[i:end]))
			i = end
			continue
		}

		// Delimiters / punctuation.
		if strings.ContainsRune("()[]{},.;", rune(ch)) {
			b.WriteString(th.synPunctuation.Render(line[i : i+1]))
			i++
			continue
		}

		// Plain UTF-8 rune (whitespace or other symbol).
		r, sz := utf8.DecodeRuneInString(line[i:])
		b.WriteRune(r)
		i += sz
	}

	return b.String(), inBlockComment
}

func scanStringLiteral(s string, start int, quote byte) int {
	n := len(s)
	i := start + 1
	for i < n {
		if s[i] == '\\' && quote != '`' && i+1 < n {
			i += 2
			continue
		}
		if s[i] == quote {
			return i + 1
		}
		i++
	}
	return n
}

func isIdentStart(b byte) bool {
	return (b >= 'a' && b <= 'z') || (b >= 'A' && b <= 'Z') || b == '_' || b == '@'
}

func isIdentContinue(b byte) bool {
	return isIdentStart(b) || (b >= '0' && b <= '9')
}

func isNumberPart(b byte) bool {
	return (b >= '0' && b <= '9') || (b >= 'a' && b <= 'f') || (b >= 'A' && b <= 'F') ||
		b == '.' || b == '_' || b == 'x' || b == 'X' || b == 'b' || b == 'o'
}

func hasLower(s string) bool {
	for _, r := range s {
		if unicode.IsLower(r) {
			return true
		}
	}
	return false
}
