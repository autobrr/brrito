package recipe

import (
	"encoding/xml"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/autobrr/bale/pkg/errors"
)

// FileFormat is the syntax of a file a recipe writes. It says how a value is
// escaped on its way into the file, so that the app reads back the value
// and nothing more.
type FileFormat string

const (
	FileFormatTOML FileFormat = "toml"
	FileFormatXML  FileFormat = "xml"
	// FileFormatQtINI is the INI of Qt's QSettings, which qBittorrent reads.
	// It differs from plain INI: a value that starts with @ has a type, and
	// an unquoted comma makes a list.
	FileFormatQtINI FileFormat = "qt-ini"
)

func (f FileFormat) String() string {
	return string(f)
}

// formatByExtension holds the extensions that name one format. Others, .conf
// among them, are used by apps that each read their own syntax, so a recipe
// names the format of such a file itself.
var formatByExtension = map[string]FileFormat{
	".toml": FileFormatTOML,
	".xml":  FileFormatXML,
}

// formatOf returns the format bale takes from the extension of a file's
// path, and "" when the extension names none.
func formatOf(filePath string) FileFormat {
	return formatByExtension[path.Ext(filePath)]
}

// position is where a placeholder stands in a line of a template.
type position int

const (
	// positionBare is outside any string, where only a plain value can go.
	positionBare position = iota
	// positionQuoted is inside a double-quoted string, where a value is
	// escaped.
	positionQuoted
	// positionComment is inside a comment, which the app does not read.
	positionComment
)

// rxpPlain matches a value that means nothing special to any format, so it
// can stand outside quotes: a port, a variant value, a version, an
// instance's name. It takes every character the store allows in a version.
var rxpPlain = regexp.MustCompile(`^[A-Za-z0-9._+~-]*$`)

// CheckValue refuses a value that no config file can hold as it is: one
// with a control character, such as a line break or an escape, or one that
// is not UTF-8. A line break would end the line the value was meant for and
// start another, and an escape would also reach the terminal that `status`
// prints the value to.
func CheckValue(value string) error {
	if !utf8.ValidString(value) {
		return errors.New("value is not valid UTF-8")
	}

	if i := strings.IndexFunc(value, unicode.IsControl); i >= 0 {
		return errors.New("value has a control character, such as a line break or a tab, at byte %d", i)
	}

	return nil
}

// position returns where a placeholder stands, from the template's text up
// to the placeholder. XML has no position that changes the escaping, since
// one escape serves text and attributes alike.
func (f FileFormat) position(before string) position {
	switch f {
	case FileFormatTOML:
		return tomlPosition(before)
	case FileFormatQtINI:
		return qtINIPosition(lastLine(before))
	case FileFormatXML:
	}

	return positionQuoted
}

// lastLine returns the text after the last line break.
func lastLine(text string) string {
	return text[strings.LastIndexByte(text, '\n')+1:]
}

// tomlPosition reads a TOML template from its start up to a placeholder. A
// string can span lines, so the scan can't start at the placeholder's line.
// A literal string, in single quotes, can't escape anything, so it counts as
// bare. A basic string, in double quotes, escapes the same on one line or
// several.
func tomlPosition(before string) position {
	// delimiter is the quote of the string the scan is in, and "" outside
	// one.
	var delimiter string

	for i := 0; i < len(before); i++ {
		rest := before[i:]

		switch {
		case delimiter == "":
			var skip int

			delimiter, skip = tomlOpen(rest)
			if skip < 0 {
				return positionComment
			}

			i += skip
		case delimiter[0] == '"' && rest[0] == '\\':
			i++
		case strings.HasPrefix(rest, delimiter):
			i += len(delimiter) - 1
			delimiter = ""
		case rest[0] == '\n' && len(delimiter) == 1:
			// A string on one line ends with it, whatever TOML makes of
			// what is left.
			delimiter = ""
		}
	}

	if delimiter == `"` || delimiter == `"""` {
		return positionQuoted
	}

	return positionBare
}

// tomlOpen reads TOML outside a string, at the start of rest. It returns the
// quote of a string that opens there, and how many more bytes the scan skips:
// the rest of a quote, or a comment up to its line break. A comment that runs
// to the end of rest gives -1.
func tomlOpen(rest string) (string, int) {
	switch {
	case strings.HasPrefix(rest, `"""`) || strings.HasPrefix(rest, "'''"):
		return rest[:3], 2
	case rest[0] == '"' || rest[0] == '\'':
		return rest[:1], 0
	case rest[0] == '#':
		return "", strings.IndexByte(rest, '\n')
	}

	return "", 0
}

// qtINIPosition reads a QSettings line up to a placeholder. QSettings takes a
// line that starts with ; as a comment, and the first = as the end of the
// key.
func qtINIPosition(before string) position {
	if strings.HasPrefix(strings.TrimLeft(before, " \t"), ";") {
		return positionComment
	}

	// A placeholder in a key or a section name is bare.
	_, value, ok := strings.Cut(before, "=")
	if !ok {
		return positionBare
	}

	quoted := false

	for i := 0; i < len(value); i++ {
		switch {
		case quoted && value[i] == '\\':
			i++
		case value[i] == '"':
			quoted = !quoted
		}
	}

	if quoted {
		return positionQuoted
	}

	return positionBare
}

// qtINIValueStart reports whether a quoted placeholder starts its value, as
// in key="{{x}}". QSettings reads a value that starts with @ as a typed one,
// such as @ByteArray(...), so there a leading @ is doubled.
func qtINIValueStart(before string) bool {
	rest, ok := strings.CutSuffix(strings.TrimRight(lastLine(before), " \t"), `"`)

	return ok && strings.HasSuffix(strings.TrimRight(rest, " \t"), "=")
}

var (
	// tomlEscaper escapes for a TOML basic string. CheckValue has refused
	// the control characters, which are the other characters it must escape.
	tomlEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	// qtINIEscaper escapes for a quoted QSettings value, the way QSettings
	// writes one.
	qtINIEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
)

// escape returns value as text that reads back as value where it stands in
// a file of the format. before is the template's text up to the placeholder.
func (f FileFormat) escape(value, before string) (string, error) {
	if err := CheckValue(value); err != nil {
		return "", err
	}

	if f == FileFormatXML {
		var b strings.Builder

		// Writing to a strings.Builder does not fail.
		_ = xml.EscapeText(&b, []byte(value))

		return b.String(), nil
	}

	switch f.position(before) {
	case positionComment:
		return value, nil
	case positionBare:
		if !rxpPlain.MatchString(value) {
			return "", errors.New("value '%s' has to be quoted, and the template puts it outside quotes", value)
		}

		return value, nil
	case positionQuoted:
	}

	if f == FileFormatTOML {
		return tomlEscaper.Replace(value), nil
	}

	escaped := qtINIEscaper.Replace(value)
	if strings.HasPrefix(escaped, "@") && qtINIValueStart(before) {
		escaped = "@" + escaped
	}

	return escaped, nil
}

// RenderFile replaces every {{name}} in the template of a file with its
// value, escaped for where it stands in a file of the format. Like Render,
// it refuses a name without a value.
func RenderFile(text string, format FileFormat, values map[string]string) (string, error) {
	names, err := Variables(text)
	if err != nil {
		return "", err
	}

	for _, name := range names {
		if _, ok := values[name]; !ok {
			return "", errors.New("unknown template variable '%s'", name)
		}
	}

	var b strings.Builder

	last := 0

	for _, loc := range rxpExpression.FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		name := strings.TrimSpace(text[start+2 : end-2])

		value, err := format.escape(values[name], text[:start])
		if err != nil {
			return "", errors.Wrap(err, "could not render {{%s}}", name)
		}

		b.WriteString(text[last:start])
		b.WriteString(value)

		last = end
	}

	b.WriteString(text[last:])

	return b.String(), nil
}

// checkPlacements holds a template to where its values can be escaped. In
// TOML and QSettings a value that can hold any text has to stand inside
// double quotes, or in a comment, since outside them no escape exists. In XML
// a value can't stand in a comment, a CDATA section or a processing
// instruction, where no escape exists either. plain says which variables only
// ever hold a plain value.
func (f FileFormat) checkPlacements(text string, plain func(name string) bool) error {
	for _, loc := range rxpExpression.FindAllStringIndex(text, -1) {
		start, end := loc[0], loc[1]
		name := strings.TrimSpace(text[start+2 : end-2])
		line := strings.Count(text[:start], "\n") + 1

		if f == FileFormatXML {
			if xmlInside(text[:start], "<!--", "-->") || xmlInside(text[:start], "<![CDATA[", "]]>") || xmlInside(text[:start], "<?", "?>") {
				return errors.New("line %d: {{%s}} stands in a comment, a CDATA section or a processing instruction, where it can't be escaped", line, name)
			}

			continue
		}

		if plain(name) {
			continue
		}

		if f.position(text[:start]) == positionBare {
			return errors.New("line %d: {{%s}} can hold any text, so it has to stand between double quotes", line, name)
		}
	}

	return nil
}

// xmlInside reports whether the end of text is inside a section that opens
// with open and closes with closing.
func xmlInside(text, open, closing string) bool {
	return strings.LastIndex(text, open) > strings.LastIndex(text, closing)
}
