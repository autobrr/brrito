package recipe

import (
	"encoding/xml"
	"path"
	"regexp"
	"strings"
	"unicode"
	"unicode/utf8"

	"github.com/autobrr/brrito/pkg/errors"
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
	// FileFormatText is a file in a syntax brrito does not know, such as
	// rTorrent's config. Its template takes no value, since nothing says
	// how one is escaped there, and the file is written as the template
	// has it.
	FileFormatText FileFormat = "text"
	// FileFormatJSON is JSON, which Transmission keeps its settings in.
	FileFormatJSON FileFormat = "json"
)

// fileFormats are the formats a file can have, in the order a message names
// them.
var fileFormats = []FileFormat{FileFormatTOML, FileFormatXML, FileFormatQtINI, FileFormatJSON, FileFormatText}

func (f FileFormat) String() string {
	return string(f)
}

// formatByExtension holds the extensions that name one format. Others, .conf
// among them, are used by apps that each read their own syntax, so a recipe
// names the format of such a file itself.
var formatByExtension = map[string]FileFormat{
	".toml": FileFormatTOML,
	".xml":  FileFormatXML,
	".json": FileFormatJSON,
}

// formatOf returns the format brrito takes from the extension of a file's
// path, and "" when the extension names none.
func formatOf(filePath string) FileFormat {
	return formatByExtension[path.Ext(filePath)]
}

// position is where a placeholder stands in a template.
type position int

const (
	// positionBare is outside any string, where only a plain value can go.
	positionBare position = iota
	// positionQuoted is inside a double-quoted string, where a value is
	// escaped.
	positionQuoted
	// positionComment is inside a comment, which the app does not read.
	positionComment
	// positionEscape is right after a backslash whose escape is not over,
	// so it would take in the start of the value. No value can go there.
	positionEscape
)

// rxpPlain matches a value that means nothing special to any format, so it
// can stand outside quotes: a port, a variant value, a version, an
// instance's name. It takes every character the store allows in a version.
var rxpPlain = regexp.MustCompile(`^[A-Za-z0-9._+~-]*$`)

const (
	hexDigits = "0123456789abcdefABCDEF"
	octDigits = "01234567"
)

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

// position returns where a placeholder stands, from the file's text up to
// it. Both scans read from the start, since a string can span lines in each
// format. For QSettings it also reports whether a value there starts an
// element of the key's value, where QSettings reads a leading @ as a type.
// XML has no position that changes the escaping, since one escape serves
// text and attributes alike, and a text file has no placeholder.
func (f FileFormat) position(before string) (position, bool) {
	switch f {
	case FileFormatTOML:
		var s tomlScan
		for i := 0; i < len(before); i++ {
			i += s.step(before[i:])
		}

		return s.position(), false
	case FileFormatQtINI:
		s := qtINIScan{start: true}
		for i := 0; i < len(before); i++ {
			i += s.step(before[i:])
		}

		at := s.position()

		return at, at == positionQuoted && s.empty
	case FileFormatJSON:
		var s jsonScan
		for i := 0; i < len(before); i++ {
			i += s.step(before[i:])
		}

		return s.position(), false
	case FileFormatXML, FileFormatText:
	}

	return positionQuoted, false
}

// tomlScan follows a TOML parser through a file. A literal string, in single
// quotes, can't escape anything, so it counts as bare. A basic string, in
// double quotes, escapes the same on one line or several.
type tomlScan struct {
	// quote is the quote of the string the scan is in, and "" outside one.
	quote   string
	comment bool
	escape  bool
}

// step reads the byte at the start of rest, and returns how many bytes after
// it it read too.
func (s *tomlScan) step(rest string) int {
	c := rest[0]

	switch {
	case s.comment:
		s.comment = c != '\n'
	case s.quote == "":
		return s.open(rest)
	case s.quote[0] == '"' && c == '\\':
		n := tomlEscapeLen(rest[1:])
		if n < 0 {
			s.escape = true

			return len(rest) - 1
		}

		return n
	case strings.HasPrefix(rest, s.quote):
		n := tomlCloseLen(rest, s.quote)
		s.quote = ""

		return n - 1
	case c == '\n' && len(s.quote) == 1:
		// A string in one quote can't run past its line. TOML refuses one
		// left open, and the scan goes on as if it had closed.
		s.quote = ""
	}

	return 0
}

// open reads a byte outside strings and comments.
func (s *tomlScan) open(rest string) int {
	switch {
	case strings.HasPrefix(rest, `"""`) || strings.HasPrefix(rest, "'''"):
		s.quote = rest[:3]

		return 2
	case rest[0] == '"' || rest[0] == '\'':
		s.quote = rest[:1]
	case rest[0] == '#':
		s.comment = true
	}

	return 0
}

func (s *tomlScan) position() position {
	switch {
	case s.comment:
		return positionComment
	case s.escape:
		return positionEscape
	case s.quote == `"` || s.quote == `"""`:
		return positionQuoted
	}

	return positionBare
}

// tomlHexEscapes are the escapes of a TOML basic string that take hex
// digits, with how many. TOML 1.1 adds \x.
var tomlHexEscapes = map[byte]int{'x': 2, 'u': 4, 'U': 8}

// tomlEscapeLen returns how many bytes an escape in a basic string takes
// after its backslash, and -1 when it runs to the end of rest unfinished. A
// backslash at the end of a line takes the spaces and line breaks after it.
func tomlEscapeLen(rest string) int {
	var n int

	switch {
	case rest == "":
		return -1
	case tomlHexEscapes[rest[0]] > 0:
		size := tomlHexEscapes[rest[0]]

		n = 1 + min(size, len(rest)-1-len(strings.TrimLeft(rest[1:], hexDigits)))
		if n == 1+size {
			return n
		}
	case strings.IndexByte(" \t\r\n", rest[0]) >= 0:
		n = len(rest) - len(strings.TrimLeft(rest, " \t\r\n"))
	default:
		return 1
	}

	if n == len(rest) {
		return -1
	}

	return n
}

// tomlCloseLen returns how many bytes end a string at the start of rest. A
// string in three quotes ends with the quotes in a row, of which up to two
// are its last characters: """a"""" holds a".
func tomlCloseLen(rest, quote string) int {
	if len(quote) == 1 {
		return 1
	}

	return len(rest) - len(strings.TrimLeft(rest, quote[:1]))
}

// jsonScan follows a JSON parser through a file. JSON has one kind of
// string and no comment, so a value is inside a string, where it is escaped,
// or outside one, where only a plain value such as a number can go.
type jsonScan struct {
	quoted bool
	escape bool
}

// step reads the byte at the start of rest, and returns how many bytes after
// it it read too.
func (s *jsonScan) step(rest string) int {
	c := rest[0]

	switch {
	case !s.quoted:
		s.quoted = c == '"'
	case c == '\\':
		n := jsonEscapeLen(rest[1:])
		if n < 0 {
			s.escape = true

			return len(rest) - 1
		}

		return n
	case c == '"':
		s.quoted = false
	}

	return 0
}

func (s *jsonScan) position() position {
	switch {
	case s.escape:
		return positionEscape
	case s.quoted:
		return positionQuoted
	}

	return positionBare
}

// jsonEscapeLen returns how many bytes an escape in a JSON string takes
// after its backslash, and -1 when it runs to the end of rest unfinished: a
// \u takes four hex digits, and every other escape one character.
func jsonEscapeLen(rest string) int {
	const size = 4

	switch {
	case rest == "":
		return -1
	case rest[0] != 'u':
		return 1
	}

	n := 1 + min(size, len(rest)-1-len(strings.TrimLeft(rest[1:], hexDigits)))
	if n < 1+size && n == len(rest) {
		return -1
	}

	return n
}

// qtINIScan follows QSettings through a file, the way readIniLine splits it
// into lines and iniUnescapedStringList reads a value:
// https://github.com/qt/qtbase/blob/v6.8.1/src/corelib/io/qsettings.cpp
type qtINIScan struct {
	// start is whether the line has had nothing but spaces yet.
	start bool
	// comment runs from a ; outside quotes to the end of the line.
	comment bool
	// section is a line that starts with [, which has no value.
	section bool
	// quoted holds across a line break, which then does not end the line.
	quoted bool
	// value is whether the = that ends the line's key is behind.
	value bool
	// empty is whether the element of the value has no text yet. A comma
	// outside quotes starts the next element of a list.
	empty  bool
	escape bool
}

// qtINIEscapes are the bytes that make one character after a backslash.
// QSettings drops a backslash before any other byte, save the digits of a
// hex or an octal escape.
const qtINIEscapes = `abfnrtv"?'\`

// step reads the byte at the start of rest, and returns how many bytes after
// it it read too.
func (s *qtINIScan) step(rest string) int {
	c := rest[0]
	start := s.start
	s.start = false

	switch {
	case s.comment:
		if isLineBreak(c) {
			s.newLine()
		}
	case c == '\\':
		return s.escapeLen(rest[1:])
	case c == '"':
		s.quoted = !s.quoted
	case s.quoted:
		s.empty = false
	case isLineBreak(c):
		s.newLine()
	case c == ';':
		s.comment = true
	default:
		s.text(c, start)
	}

	return 0
}

func (s *qtINIScan) newLine() {
	*s = qtINIScan{start: true}
}

// text reads a byte outside quotes and comments that is no backslash, quote
// or line break.
func (s *qtINIScan) text(c byte, start bool) {
	switch {
	case c == ' ' || c == '\t':
		// QSettings skips spaces before a line and before an element.
		s.start = start
	case start && c == '[':
		s.section = true
	case s.section:
	case !s.value:
		s.value, s.empty = c == '=', true
	case c == ',':
		s.empty = true
	default:
		s.empty = false
	}
}

// escapeLen reads an escape from the byte after its backslash, and returns
// how many bytes it took. A hex or an octal escape takes digits for as long
// as they come, so one at the end of the text would take digits of a value
// that follows.
func (s *qtINIScan) escapeLen(rest string) int {
	if rest == "" {
		s.escape = true

		return 0
	}

	c := rest[0]

	switch {
	case c == 'x' || strings.IndexByte(octDigits, c) >= 0:
		digits := octDigits
		if c == 'x' {
			digits = hexDigits
		}

		n := len(rest) - len(strings.TrimLeft(rest[1:], digits))
		s.escape = n == len(rest)
		// \x without a digit makes nothing.
		s.empty = s.empty && c == 'x' && n == 1

		return n
	case isLineBreak(c):
		// A backslash before a line break joins two lines, and \r\n and
		// \n\r are one line break.
		if len(rest) > 1 && isLineBreak(rest[1]) && rest[1] != c {
			return 2
		}
	case strings.IndexByte(qtINIEscapes, c) >= 0:
		s.empty = false
	}

	return 1
}

func (s *qtINIScan) position() position {
	switch {
	case s.comment:
		return positionComment
	case s.escape:
		return positionEscape
	case s.quoted && s.value:
		return positionQuoted
	}

	// A key or a section name is bare, quotes and all.
	return positionBare
}

func isLineBreak(c byte) bool {
	return c == '\n' || c == '\r'
}

var (
	// tomlEscaper escapes for a TOML basic string. CheckValue has refused
	// the control characters, which are the other characters it must escape.
	tomlEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	// qtINIEscaper escapes for a quoted QSettings value, the way QSettings
	// writes one.
	qtINIEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
	// jsonEscaper escapes for a JSON string, which CheckValue leaves the
	// same two characters to escape in.
	jsonEscaper = strings.NewReplacer(`\`, `\\`, `"`, `\"`)
)

// escape returns value as text that reads back as value where it stands in
// a file of the format. before is the file's text up to the value, as
// rendered so far: whether a value starts an element of a QSettings value
// depends on the values before it.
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

	at, starts := f.position(before)

	switch at {
	case positionComment:
		return value, nil
	case positionEscape:
		return "", errors.New("the template puts the value right after a backslash, whose escape would take in its start")
	case positionBare:
		if !rxpPlain.MatchString(value) {
			return "", errors.New("value '%s' has to be quoted, and the template puts it outside quotes", value)
		}

		return value, nil
	case positionQuoted:
	}

	switch f {
	case FileFormatTOML:
		return tomlEscaper.Replace(value), nil
	case FileFormatJSON:
		return jsonEscaper.Replace(value), nil
	case FileFormatXML, FileFormatQtINI, FileFormatText:
	}

	escaped := qtINIEscaper.Replace(value)
	if starts && strings.HasPrefix(escaped, "@") {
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

		b.WriteString(text[last:start])

		value, err := format.escape(values[name], b.String())
		if err != nil {
			return "", errors.Wrap(err, "could not render {{%s}}", name)
		}

		b.WriteString(value)

		last = end
	}

	b.WriteString(text[last:])

	return b.String(), nil
}

// checkPlacements holds a template to where its values can be escaped. In
// TOML, JSON and QSettings a value that can hold any text has to stand inside
// double quotes, or in a comment, since outside them no escape exists, and
// no value can follow a backslash whose escape is not over. In XML a value
// can't stand in a comment, a CDATA section or a processing instruction,
// where no escape exists either. plain says which variables only ever hold a
// plain value.
//
// The scan of the template finds each value where the scan of the rendered
// file does: a value escaped for where it stands leaves the scan as the
// placeholder did.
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

		switch at, _ := f.position(text[:start]); {
		case at == positionEscape:
			return errors.New("line %d: {{%s}} stands right after a backslash, whose escape would take in the start of the value", line, name)
		case at == positionBare && !plain(name):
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
