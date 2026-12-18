package recipe

import (
	"encoding/json/v2"
	"encoding/xml"
	"testing"

	"github.com/pelletier/go-toml/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

// tricky holds every character that means something in one of the formats.
const tricky = `@a "b" \c 'd' <e> &f; g,h=i #j [k] {l} ${m} %n ünï`

func TestCheckValue(t *testing.T) {
	for _, value := range []string{"", "127.0.0.1", tricky, "pass word"} {
		require.NoError(t, CheckValue(value), value)
	}

	tests := []struct {
		name    string
		value   string
		wantErr string
	}{
		{name: "line_break", value: "a\nb", wantErr: "value has a control character, such as a line break or a tab, at byte 1"},
		{name: "carriage_return", value: "a\rb", wantErr: "at byte 1"},
		{name: "tab", value: "\tb", wantErr: "at byte 0"},
		{name: "escape", value: "a\x1b[2J", wantErr: "at byte 1"},
		{name: "delete", value: "a\x7f", wantErr: "at byte 1"},
		// A C1 control, which some terminals take as the start of a
		// sequence.
		{name: "c1_control", value: "a\u009b", wantErr: "at byte 1"},
		{name: "nul", value: "a\x00", wantErr: "at byte 1"},
		{name: "not_utf8", value: "a\xff", wantErr: "value is not valid UTF-8"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			require.ErrorContains(t, CheckValue(tt.value), tt.wantErr)
		})
	}
}

func TestFormatOf(t *testing.T) {
	assert.Equal(t, FileFormatTOML, formatOf("{{config_dir}}/config.toml"))
	assert.Equal(t, FileFormatXML, formatOf("{{config_dir}}/config.xml"))
	assert.Equal(t, FileFormatJSON, formatOf("{{config_dir}}/settings.json"))
	assert.Equal(t, FileFormat(""), formatOf("{{config_dir}}/qBittorrent.conf"))
	assert.Equal(t, FileFormat(""), formatOf("{{config_dir}}/settings"))
}

// A value read back by a TOML parser is the value that went in.
func TestRenderFile_TOML(t *testing.T) {
	text := "# for {{owner}}: {{inputs.free}}\nfree = \"{{inputs.free}}\"\nport = {{inputs.port}}\ntable = { key = \"x{{inputs.free}}y\" }\n"

	out, err := RenderFile(text, FileFormatTOML, map[string]string{
		"owner":       "ze0s",
		"inputs.free": tricky,
		"inputs.port": "7474",
	})
	require.NoError(t, err)

	// A comment takes the value as it is.
	assert.Contains(t, out, "# for ze0s: "+tricky+"\n")

	var got struct {
		Free  string            `toml:"free"`
		Port  int               `toml:"port"`
		Table map[string]string `toml:"table"`
	}
	require.NoError(t, toml.Unmarshal([]byte(out), &got))
	assert.Equal(t, tricky, got.Free)
	assert.Equal(t, 7474, got.Port)
	assert.Equal(t, "x"+tricky+"y", got.Table["key"])
}

// A value read back by a JSON parser is the value that went in, whatever
// stands before it: an escaped quote or backslash in a string ends nothing.
func TestRenderFile_JSON(t *testing.T) {
	text := `{
    "before": "a \" b \\",
    "free": "{{inputs.free}}",
    "port": {{inputs.port}},
    "nested": {"key": ["x{{inputs.free}}y", "\u00e9{{inputs.free}}"]},
    "{{inputs.name}}": true
}
`

	out, err := RenderFile(text, FileFormatJSON, map[string]string{
		"inputs.free": tricky,
		"inputs.port": "9091",
		"inputs.name": "rpc-url",
	})
	require.NoError(t, err)

	var got struct {
		Free   string `json:"free"`
		Port   int    `json:"port"`
		Nested struct {
			Key []string `json:"key"`
		} `json:"nested"`
		Named bool `json:"rpc-url"`
	}
	require.NoError(t, json.Unmarshal([]byte(out), &got))
	assert.Equal(t, tricky, got.Free)
	assert.Equal(t, 9091, got.Port)
	assert.Equal(t, []string{"x" + tricky + "y", "\u00e9" + tricky}, got.Nested.Key)
	assert.True(t, got.Named)
}

// A value in a basic string that spans lines reads back the same, with what
// looks like a comment or another string around it.
func TestRenderFile_TOMLMultiline(t *testing.T) {
	text := "key = \"\"\"\nsay 'hi' # {{inputs.free}}\n\"\"\"\nother = \"{{inputs.free}}\"\n"
	value := tricky + ` """ '''`

	out, err := RenderFile(text, FileFormatTOML, map[string]string{"inputs.free": value})
	require.NoError(t, err)

	var got struct {
		Key   string `toml:"key"`
		Other string `toml:"other"`
	}
	require.NoError(t, toml.Unmarshal([]byte(out), &got))
	assert.Equal(t, "say 'hi' # "+value+"\n", got.Key)
	assert.Equal(t, value, got.Other)
}

// A value read back by an XML parser is the value that went in, in text and
// in an attribute.
func TestRenderFile_XML(t *testing.T) {
	text := "<Config>\n  <Name attr=\"{{inputs.free}}\">{{inputs.free}}</Name>\n  <Port>{{inputs.port}}</Port>\n</Config>\n"

	out, err := RenderFile(text, FileFormatXML, map[string]string{"inputs.free": tricky, "inputs.port": "8989"})
	require.NoError(t, err)

	var got struct {
		Name struct {
			Attr string `xml:"attr,attr"`
			Text string `xml:",chardata"`
		} `xml:"Name"`
		Port int `xml:"Port"`
	}
	require.NoError(t, xml.Unmarshal([]byte(out), &got))
	assert.Equal(t, tricky, got.Name.Attr)
	assert.Equal(t, tricky, got.Name.Text)
	assert.Equal(t, 8989, got.Port)
}

// What QSettings reads back is checked against qBittorrent in the review of
// this change. Here the text is pinned.
func TestRenderFile_QtINI(t *testing.T) {
	tests := []struct {
		name  string
		text  string
		value string
		want  string
	}{
		{
			name:  "quoted",
			text:  `Key="{{inputs.free}}"`,
			value: `a"b\c;d,e=f`,
			want:  `Key="a\"b\\c;d,e=f"`,
		},
		{
			// QSettings reads @ at the start of a value as a type.
			name:  "at_at_the_start",
			text:  `WebUI\Username="{{inputs.free}}"`,
			value: "@ByteArray(x)",
			want:  `WebUI\Username="@@ByteArray(x)"`,
		},
		{
			name:  "at_at_the_start_with_spaces",
			text:  `Key = "{{inputs.free}}"`,
			value: "@x",
			want:  `Key = "@@x"`,
		},
		{
			// Only the start of the value has a meaning.
			name:  "at_inside",
			text:  `Key="x{{inputs.free}}"`,
			value: "@y",
			want:  `Key="x@y"`,
		},
		{
			// A comma outside quotes makes a list, and QSettings reads @
			// at the start of each element as a type.
			name:  "at_in_an_element_of_a_list",
			text:  `Key="a", "{{inputs.free}}"`,
			value: "@y",
			want:  `Key="a", "@@y"`,
		},
		{
			name:  "at_after_empty_quotes",
			text:  `Key="" "{{inputs.free}}"`,
			value: "@y",
			want:  `Key="" "@@y"`,
		},
		{
			name:  "at_after_text_outside_quotes",
			text:  `Key=x"{{inputs.free}}"`,
			value: "@y",
			want:  `Key=x"@y"`,
		},
		{
			name:  "at_after_a_tab",
			text:  "Key=\t\"{{inputs.free}}\"",
			value: "@y",
			want:  "Key=\t\"@@y\"",
		},
		{
			// \x without a hex digit makes nothing, and \101 makes A.
			name:  "at_after_an_empty_hex_escape",
			text:  `Key="\x" "{{inputs.free}}"`,
			value: "@y",
			want:  `Key="\x" "@@y"`,
		},
		{
			name:  "at_after_an_octal_escape",
			text:  `Key="\101" "{{inputs.free}}"`,
			value: "@y",
			want:  `Key="\101" "@y"`,
		},
		{
			name:  "at_after_an_escape",
			text:  `Key="\"{{inputs.free}}"`,
			value: "@y",
			want:  `Key="\"@y"`,
		},
		{
			// A backslash drops a byte that starts no escape.
			name:  "at_after_a_dropped_escape",
			text:  `Key="\q{{inputs.free}}"`,
			value: "@y",
			want:  `Key="\q@@y"`,
		},
		{
			// A line break between quotes is part of the value.
			name:  "at_after_a_line_break_in_quotes",
			text:  "Key=\"\n{{inputs.free}}\"",
			value: "@y",
			want:  "Key=\"\n@y\"",
		},
		{
			name:  "at_on_the_line_after_a_list",
			text:  "A=\"a\", \"b\"\nKey=\"{{inputs.free}}\"",
			value: "@y",
			want:  "A=\"a\", \"b\"\nKey=\"@@y\"",
		},
		{
			name:  "comment",
			text:  `; set to {{inputs.free}}`,
			value: `a"b\c`,
			want:  `; set to a"b\c`,
		},
		{
			name:  "plain_outside_quotes",
			text:  `Port={{inputs.free}}`,
			value: "8080",
			want:  `Port=8080`,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			out, err := RenderFile(tt.text, FileFormatQtINI, map[string]string{"inputs.free": tt.value})
			require.NoError(t, err)
			assert.Equal(t, tt.want, out)
		})
	}
}

// Whether a value starts an element depends on the values before it, so the
// render reads the file as rendered so far.
func TestRenderFile_QtINIAfterAnEmptyValue(t *testing.T) {
	out, err := RenderFile(`Key="{{inputs.first}}{{inputs.second}}"`, FileFormatQtINI, map[string]string{
		"inputs.first":  "",
		"inputs.second": "@y",
	})
	require.NoError(t, err)
	assert.Equal(t, `Key="@@y"`, out)

	out, err = RenderFile(`Key="{{inputs.first}}{{inputs.second}}"`, FileFormatQtINI, map[string]string{
		"inputs.first":  "@",
		"inputs.second": "@y",
	})
	require.NoError(t, err)
	assert.Equal(t, `Key="@@@y"`, out)
}

// A value right after a backslash would lose its start to the escape, so the
// render refuses it, plain or not.
func TestRenderFile_AfterABackslash(t *testing.T) {
	tests := []struct {
		name   string
		format FileFormat
		text   string
	}{
		{name: "toml", format: FileFormatTOML, text: `key = "C:\{{inputs.free}}"`},
		{name: "toml_unicode", format: FileFormatTOML, text: `key = "\u00{{inputs.free}}"`},
		{name: "toml_line_end", format: FileFormatTOML, text: "key = \"\"\"a\\\n  {{inputs.free}}\"\"\""},
		{name: "json", format: FileFormatJSON, text: `{"key": "C:\{{inputs.free}}"}`},
		{name: "json_unicode", format: FileFormatJSON, text: `{"key": "\u00{{inputs.free}}"}`},
		{name: "qt_ini", format: FileFormatQtINI, text: `Key="C:\{{inputs.free}}"`},
		{name: "qt_ini_outside_quotes", format: FileFormatQtINI, text: `Key=C:\{{inputs.free}}`},
		{name: "qt_ini_hex", format: FileFormatQtINI, text: `Key="\x4{{inputs.free}}"`},
		{name: "qt_ini_octal", format: FileFormatQtINI, text: `Key="\0{{inputs.free}}"`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := RenderFile(tt.text, tt.format, map[string]string{"inputs.free": "1"})
			require.EqualError(t, err, "could not render {{inputs.free}}: the template puts the value right after a backslash, whose escape would take in its start")
		})
	}
}

// A value outside quotes stands as it is, so it may hold nothing that means
// something there. Parse keeps such values out of templates, and the render
// holds to it all the same.
func TestRenderFile_OutsideQuotes(t *testing.T) {
	tests := []struct {
		name   string
		format FileFormat
		text   string
	}{
		{name: "toml_bare", format: FileFormatTOML, text: "key = {{inputs.free}}\n"},
		{name: "toml_literal_string", format: FileFormatTOML, text: "key = '{{inputs.free}}'\n"},
		{name: "toml_after_a_closed_string", format: FileFormatTOML, text: "key = \"a\\\"\" {{inputs.free}}\n"},
		{name: "json_bare", format: FileFormatJSON, text: "{\"key\": {{inputs.free}}}\n"},
		{name: "json_after_a_closed_string", format: FileFormatJSON, text: "{\"a\\\"\": {{inputs.free}}}\n"},
		{name: "json_after_an_escaped_backslash", format: FileFormatJSON, text: "{\"a\\\\\": {{inputs.free}}}\n"},
		{name: "qt_ini_bare", format: FileFormatQtINI, text: "Key={{inputs.free}}\n"},
		{name: "qt_ini_key", format: FileFormatQtINI, text: "{{inputs.free}}=1\n"},
		{name: "qt_ini_section", format: FileFormatQtINI, text: "[{{inputs.free}}]\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := RenderFile(tt.text, tt.format, map[string]string{"inputs.free": "a b"})
			require.EqualError(t, err, "could not render {{inputs.free}}: value 'a b' has to be quoted, and the template puts it outside quotes")

			// Every value a plain variable can hold, a version such as a
			// custom build's name included.
			for _, value := range []string{"7474", "5.3.1+lt2.1", "1.0~rc1", "qbittorrent-racing"} {
				_, err = RenderFile(tt.text, tt.format, map[string]string{"inputs.free": value})
				require.NoError(t, err, value)
			}
		})
	}
}

func TestRenderFile_Errors(t *testing.T) {
	_, err := RenderFile(`key = "{{inputs.free}}"`, FileFormatTOML, map[string]string{"inputs.free": "a\nb"})
	require.EqualError(t, err, "could not render {{inputs.free}}: value has a control character, such as a line break or a tab, at byte 1")

	_, err = RenderFile(`key = "{{inputs.other}}"`, FileFormatTOML, map[string]string{})
	require.EqualError(t, err, "unknown template variable 'inputs.other'")

	_, err = RenderFile(`key = "{{ if x }}"`, FileFormatTOML, map[string]string{})
	require.ErrorContains(t, err, "unsupported template expression")
}

func TestCheckPlacements(t *testing.T) {
	plain := func(name string) bool { return name == "inputs.port" }

	tests := []struct {
		name    string
		format  FileFormat
		text    string
		wantErr string
	}{
		{name: "toml_quoted", format: FileFormatTOML, text: "a = 1\nkey = \"{{inputs.free}}\"\n"},
		{name: "toml_comment", format: FileFormatTOML, text: "# {{inputs.free}}\nkey = 1 # {{inputs.free}}\n"},
		{name: "toml_plain_bare", format: FileFormatTOML, text: "port = {{inputs.port}}\n"},
		{name: "toml_bare", format: FileFormatTOML, text: "a = 1\nkey = {{inputs.free}}\n", wantErr: "line 2: {{inputs.free}} can hold any text, so it has to stand between double quotes"},
		{name: "toml_literal", format: FileFormatTOML, text: "key = '{{inputs.free}}'\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "toml_hash_in_a_string", format: FileFormatTOML, text: "key = \"#\" {{inputs.free}}\n", wantErr: "line 1: {{inputs.free}}"},
		// A string can span lines, and so can what it is.
		{name: "toml_multiline_basic", format: FileFormatTOML, text: "key = \"\"\"\nsay \"hi\" # {{inputs.free}}\n\"\"\"\n"},
		{name: "toml_multiline_literal", format: FileFormatTOML, text: "key = '''\na \" {{inputs.free}}\n'''\n", wantErr: "line 2: {{inputs.free}}"},
		{name: "toml_after_a_multiline_string", format: FileFormatTOML, text: "key = \"\"\"\na\n\"\"\"\nother = {{inputs.free}}\n", wantErr: "line 4: {{inputs.free}}"},
		{name: "toml_after_a_comment", format: FileFormatTOML, text: "# \"\nkey = {{inputs.free}}\n", wantErr: "line 2: {{inputs.free}}"},
		{name: "toml_quoted_after_a_comment", format: FileFormatTOML, text: "# '\nkey = \"{{inputs.free}}\"\n"},
		{name: "toml_quotes_in_a_literal_string", format: FileFormatTOML, text: "key = '\"{{inputs.free}}\"'\n", wantErr: "line 1: {{inputs.free}}"},
		// A literal string escapes nothing, so its backslash ends nothing.
		{name: "toml_literal_string_ends_in_a_backslash", format: FileFormatTOML, text: "key = ['C:\\', \"{{inputs.free}}\"]\n"},
		{name: "toml_string_left_open", format: FileFormatTOML, text: "key = \"a\nother = {{inputs.free}}\n", wantErr: "line 2: {{inputs.free}}"},
		// """a"""" holds a", so the string ends after the fourth quote.
		{name: "toml_quotes_end_a_multiline_string", format: FileFormatTOML, text: "key = [\"\"\"a\"\"\"\", {{inputs.free}}]\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "toml_five_quotes_end_a_multiline_string", format: FileFormatTOML, text: "key = [\"\"\"a\"\"\"\"\", {{inputs.free}}]\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "toml_multiline_string_starts_with_a_quote", format: FileFormatTOML, text: "key = [\"\"\"\"a\"\"\", {{inputs.free}}]\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "toml_quoted_after_quotes_end_a_multiline_string", format: FileFormatTOML, text: "key = [\"\"\"a\"\"\"\", \"{{inputs.free}}\"]\n"},
		{name: "toml_after_a_backslash", format: FileFormatTOML, text: "key = \"C:\\{{inputs.port}}\"\n", wantErr: "line 1: {{inputs.port}} stands right after a backslash, whose escape would take in the start of the value"},
		{name: "toml_after_an_open_unicode_escape", format: FileFormatTOML, text: "key = \"\\u00{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}} stands right after a backslash"},
		{name: "toml_after_an_open_hex_escape", format: FileFormatTOML, text: "key = \"\\x{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}} stands right after a backslash"},
		{name: "toml_after_three_digits_of_a_unicode_escape", format: FileFormatTOML, text: "key = \"\\u004{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}} stands right after a backslash"},
		{name: "toml_after_a_unicode_escape", format: FileFormatTOML, text: "key = \"\\u0041{{inputs.free}}\"\n"},
		{name: "toml_after_a_line_ending_backslash", format: FileFormatTOML, text: "key = \"\"\"a\\\n  {{inputs.free}}\"\"\"\n", wantErr: "line 2: {{inputs.free}} stands right after a backslash"},
		{name: "toml_after_a_line_ending_backslash_and_text", format: FileFormatTOML, text: "key = \"\"\"a\\\n  b {{inputs.free}}\"\"\"\n"},
		{name: "toml_after_an_escaped_backslash", format: FileFormatTOML, text: "key = \"C:\\\\{{inputs.free}}\"\n"},
		{name: "toml_backslash_in_a_literal_string", format: FileFormatTOML, text: "key = 'C:\\{{inputs.port}}'\n"},
		{name: "toml_backslash_in_a_comment", format: FileFormatTOML, text: "# C:\\{{inputs.free}}\n"},
		{name: "qt_ini_quoted", format: FileFormatQtINI, text: "[S]\nKey=\"{{inputs.free}}\"\n"},
		{name: "qt_ini_comment", format: FileFormatQtINI, text: "; {{inputs.free}}\n"},
		{name: "qt_ini_plain_bare", format: FileFormatQtINI, text: "Port={{inputs.port}}\n"},
		{name: "qt_ini_bare", format: FileFormatQtINI, text: "[S]\nKey={{inputs.free}}\n", wantErr: "line 2: {{inputs.free}} can hold any text"},
		{name: "qt_ini_after_a_closed_quote", format: FileFormatQtINI, text: "Key=\"a\\\"\"{{inputs.free}}\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "qt_ini_after_a_comment", format: FileFormatQtINI, text: "; it's \"\nKey={{inputs.free}}\n", wantErr: "line 2: {{inputs.free}}"},
		// A comment ends with its line, whatever comes before the break.
		{name: "qt_ini_backslash_ends_a_comment", format: FileFormatQtINI, text: "; C:\\\nKey={{inputs.free}}\n", wantErr: "line 2: {{inputs.free}}"},
		{name: "qt_ini_indented_comment", format: FileFormatQtINI, text: "  ; {{inputs.free}}\n"},
		// A ; outside quotes starts a comment anywhere on a line, and one
		// between quotes does not.
		{name: "qt_ini_comment_after_a_value", format: FileFormatQtINI, text: "Key=a ; {{inputs.free}}\n"},
		{name: "qt_ini_semicolon_in_quotes", format: FileFormatQtINI, text: "Key=\"a;\" {{inputs.free}}\n", wantErr: "line 1: {{inputs.free}}"},
		// A key and a section have no quotes: they are part of the name.
		{name: "qt_ini_quotes_in_a_key", format: FileFormatQtINI, text: "\"{{inputs.free}}\"=1\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "qt_ini_quotes_in_a_section", format: FileFormatQtINI, text: "[a=\"{{inputs.free}}\"]\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "qt_ini_section_on_a_later_line", format: FileFormatQtINI, text: "Key=1\n[a=\"{{inputs.free}}\"]\n", wantErr: "line 2: {{inputs.free}}"},
		{name: "qt_ini_indented_section", format: FileFormatQtINI, text: " \t[a=\"{{inputs.free}}\"]\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "qt_ini_bracket_in_a_key", format: FileFormatQtINI, text: "a[0]=\"{{inputs.free}}\"\n"},
		// A backslash escapes outside quotes too.
		{name: "qt_ini_escaped_quote_outside_quotes", format: FileFormatQtINI, text: "Key=a\\\"{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "qt_ini_value_over_two_lines", format: FileFormatQtINI, text: "Key=\"a\nb {{inputs.free}}\"\n"},
		{name: "qt_ini_after_a_value_over_two_lines", format: FileFormatQtINI, text: "Key=\"a\nb\" {{inputs.free}}\n", wantErr: "line 2: {{inputs.free}}"},
		{name: "qt_ini_joined_lines", format: FileFormatQtINI, text: "Key=a\\\n\"{{inputs.free}}\"\n"},
		// A backslash joins one line break, and \n\n is two.
		{name: "qt_ini_blank_line_after_joined_lines", format: FileFormatQtINI, text: "Key=a\\\n\n\"{{inputs.free}}\"\n", wantErr: "line 3: {{inputs.free}}"},
		{name: "qt_ini_joined_lines_crlf", format: FileFormatQtINI, text: "Key=a\\\r\n\"{{inputs.free}}\"\r\n"},
		{name: "qt_ini_after_a_backslash", format: FileFormatQtINI, text: "Key=\"C:\\{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}} stands right after a backslash"},
		{name: "qt_ini_plain_after_a_backslash", format: FileFormatQtINI, text: "Key=a\\{{inputs.port}}\n", wantErr: "line 1: {{inputs.port}} stands right after a backslash"},
		{name: "qt_ini_after_a_hex_escape", format: FileFormatQtINI, text: "Key=\"\\x41{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}} stands right after a backslash"},
		{name: "qt_ini_after_a_hex_escape_with_letters", format: FileFormatQtINI, text: "Key=\"\\x4a{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}} stands right after a backslash"},
		{name: "qt_ini_after_an_octal_escape", format: FileFormatQtINI, text: "Key=\"\\0{{inputs.free}}\"\n", wantErr: "line 1: {{inputs.free}} stands right after a backslash"},
		{name: "qt_ini_after_a_hex_escape_and_text", format: FileFormatQtINI, text: "Key=\"\\x41 {{inputs.free}}\"\n"},
		{name: "qt_ini_after_an_escaped_backslash", format: FileFormatQtINI, text: "Key=\"C:\\\\{{inputs.free}}\"\n"},
		{name: "qt_ini_backslash_in_a_comment", format: FileFormatQtINI, text: "; C:\\{{inputs.free}}\n"},
		{name: "json_quoted", format: FileFormatJSON, text: "{\n  \"key\": \"{{inputs.free}}\"\n}\n"},
		{name: "json_plain_bare", format: FileFormatJSON, text: "{\"port\": {{inputs.port}}}\n"},
		{name: "json_bare", format: FileFormatJSON, text: "{\n  \"key\": {{inputs.free}}\n}\n", wantErr: "line 2: {{inputs.free}} can hold any text, so it has to stand between double quotes"},
		// JSON has no comment and no second kind of quote.
		{name: "json_single_quotes", format: FileFormatJSON, text: "{\"key\": '{{inputs.free}}'}\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "json_hash", format: FileFormatJSON, text: "# {{inputs.free}}\n", wantErr: "line 1: {{inputs.free}}"},
		{name: "json_after_an_escaped_quote", format: FileFormatJSON, text: "{\"key\": \"a\\\" {{inputs.free}}\"}\n"},
		{name: "json_after_a_backslash", format: FileFormatJSON, text: "{\"key\": \"a\\{{inputs.port}}\"}\n", wantErr: "line 1: {{inputs.port}} stands right after a backslash"},
		{name: "json_in_a_unicode_escape", format: FileFormatJSON, text: "{\"key\": \"\\u00{{inputs.port}}\"}\n", wantErr: "line 1: {{inputs.port}} stands right after a backslash"},
		{name: "json_after_a_unicode_escape", format: FileFormatJSON, text: "{\"key\": \"\\u00e9{{inputs.free}}\"}\n"},
		{name: "xml_anywhere", format: FileFormatXML, text: "<a b=\"{{inputs.free}}\">{{inputs.free}}</a>\n<!-- c -->{{inputs.free}}\n"},
		{name: "xml_comment", format: FileFormatXML, text: "<a>\n<!-- {{inputs.port}} -->\n</a>\n", wantErr: "line 2: {{inputs.port}} stands in a comment, a CDATA section or a processing instruction, where it can't be escaped"},
		{name: "xml_cdata", format: FileFormatXML, text: "<a><![CDATA[{{inputs.free}}]]></a>\n", wantErr: "line 1: {{inputs.free}} stands in a comment"},
		{name: "xml_instruction", format: FileFormatXML, text: "<?app {{inputs.free}}?>\n<a/>\n", wantErr: "line 1: {{inputs.free}} stands in a comment"},
		{name: "xml_after_a_comment", format: FileFormatXML, text: "<!-- c -->\n<a>{{inputs.free}}</a>\n"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			err := tt.format.checkPlacements(tt.text, plain)
			if tt.wantErr == "" {
				require.NoError(t, err)

				return
			}

			require.ErrorContains(t, err, tt.wantErr)
		})
	}
}
