package cli

import (
	"cmp"
	"context"
	"fmt"
	"io"
	"os"
	"strconv"
	"strings"

	"github.com/autobrr/brrito/pkg/errors"

	"charm.land/huh/v2"
	"github.com/charmbracelet/colorprofile"
	"golang.org/x/sys/unix"
)

// accessibleEnv turns the forms of brrito init into plain questions, one line
// each, which a screen reader can follow and a test can answer.
const accessibleEnv = "BRRITO_ACCESSIBLE"

// noneAnswer is what clears a value in the plain questions, where an empty
// line keeps the value there is.
const noneAnswer = "-"

// errCanceled reports that the person left the questions before the last.
var errCanceled = errors.Sentinel("nothing was changed")

// isTerminal reports whether both ends are terminals, which a form needs.
func isTerminal(in io.Reader, out io.Writer) bool {
	return isTTY(in) && isTTY(out)
}

func isTTY(stream any) bool {
	file, ok := stream.(*os.File)
	if !ok {
		return false
	}

	_, err := unix.IoctlGetTermios(int(file.Fd()), unix.TCGETS)

	return err == nil
}

// accessible reports whether the environment asks for the plain questions.
func accessible(environ []string) bool {
	for _, entry := range environ {
		if value, ok := strings.CutPrefix(entry, accessibleEnv+"="); ok {
			return value != "" && value != "0" && value != "false"
		}
	}

	return false
}

// question is one field of a screen. Exactly one of text, choice, picks and
// yes is set: it holds the default going in and the answer coming out.
type question struct {
	title string
	// help is shown with the question, and can be empty.
	help string

	text *string
	// optional lets the text be empty. Without it an empty answer is
	// refused.
	optional bool
	// check refuses a text that is not empty.
	check func(value string) error

	choice *string
	picks  *[]string
	// options are what a choice or picks offer.
	options []option

	yes *bool
}

// option is one value of a choice or of picks, and how the form names it.
type option struct {
	label string
	value string
}

// prompter asks the questions of brrito init. On a terminal it shows them as
// huh forms. In accessible mode it asks them a line at a time through huh's
// accessible mode, which is also how the tests answer.
type prompter struct {
	in         *lineReader
	out        io.Writer
	accessible bool
}

func newPrompter(in io.Reader, out io.Writer, environ []string) *prompter {
	p := &prompter{in: &lineReader{r: in}, out: out, accessible: accessible(environ)}

	// huh styles its plain questions whatever they are written to. The
	// writer takes the styling out where the output is no terminal, and the
	// colors where NO_COLOR is set.
	if p.accessible {
		p.out = colorprofile.NewWriter(out, environ)
	}

	return p
}

// ask shows the questions as one screen and fills in the answers. It
// returns an error that matches errCanceled when the person leaves, or the
// input ends, before the last answer.
func (p *prompter) ask(ctx context.Context, questions ...question) error {
	if err := p.run(ctx, questions); err != nil {
		return err
	}

	for _, q := range questions {
		if q.text == nil {
			continue
		}

		*q.text = strings.TrimSpace(*q.text)
		if p.accessible && q.optional && *q.text == noneAnswer {
			*q.text = ""
		}
	}

	return nil
}

func (p *prompter) run(ctx context.Context, questions []question) error {
	if !p.accessible {
		fields := make([]huh.Field, 0, len(questions))
		for n := range questions {
			fields = append(fields, p.field(&questions[n]))
		}

		// The form reads the keys itself, so it sees Ctrl-C as one.
		err := huh.NewForm(huh.NewGroup(fields...)).WithInput(p.in.r).WithOutput(p.out).RunWithContext(ctx)
		if errors.Is(err, huh.ErrUserAborted) || ctx.Err() != nil {
			return errors.Wrap(errCanceled, "canceled")
		}

		if err != nil {
			return errors.Wrap(err, "could not show the questions")
		}

		return nil
	}

	// huh waits for a line with no way to stop it, so the wait goes on
	// beside a canceled context, and ends with brrito.
	done := make(chan error, 1)

	go func() {
		done <- p.runPlain(questions)
	}()

	select {
	case <-ctx.Done():
		return errors.Wrap(errCanceled, "canceled")
	case err := <-done:
		return err
	}
}

// runPlain asks the questions a line at a time. huh's plain questions show
// no description, so the help goes on a line of its own ahead of each.
func (p *prompter) runPlain(questions []question) error {
	for n := range questions {
		q := &questions[n]

		if q.help != "" {
			fmt.Fprintln(p.out, q.help)
		}

		form := huh.NewForm(huh.NewGroup(p.field(q))).WithAccessible(true).WithInput(p.in).WithOutput(p.out)
		if err := form.Run(); err != nil {
			return errors.Wrap(err, "could not ask the questions")
		}

		// huh takes the end of the input for an empty answer, which would
		// say yes to a question whose default is yes.
		if p.in.starved {
			return errors.Wrap(errCanceled, "the input ended before the last answer")
		}
	}

	return nil
}

// field returns the huh field of a question. The plain questions show no
// default either, so there it goes into the title.
func (p *prompter) field(q *question) huh.Field {
	switch {
	case q.text != nil:
		return huh.NewInput().Title(p.title(q, *q.text)).Description(q.help).Value(q.text).Validate(p.checkText(q))
	case q.choice != nil:
		return huh.NewSelect[string]().Title(p.title(q, *q.choice)).Description(q.help).Options(p.options(q.options)...).Value(q.choice)
	case q.picks != nil:
		// huh sizes the list to its options and then takes the lines of
		// the title and the description off, which hides the last options.
		height := len(q.options) + 1
		if q.help != "" {
			height++
		}

		return huh.NewMultiSelect[string]().Title(q.title).Description(q.help).Options(p.options(q.options)...).Height(height).Value(q.picks)
	default:
		return huh.NewConfirm().Title(q.title).Description(q.help).Value(q.yes)
	}
}

// title is the question, and in the plain questions the answer an empty
// line gives.
func (p *prompter) title(q *question, value string) string {
	switch {
	case !p.accessible:
		return q.title
	case value == "" && q.optional:
		return q.title + " [none]"
	case value == "":
		return q.title
	case q.text != nil && q.optional:
		return q.title + " [" + value + ", " + noneAnswer + " for none]"
	default:
		return q.title + " [" + value + "]"
	}
}

// checkText checks an answer as the form will keep it. The plain questions
// hand over the line as it was typed, where an empty one stands for the
// value there is.
func (p *prompter) checkText(q *question) func(string) error {
	fallback := *q.text

	return func(answer string) error {
		value := strings.TrimSpace(answer)

		if p.accessible {
			value = cmp.Or(value, fallback)

			if q.optional && value == noneAnswer {
				value = ""
			}
		}

		switch {
		case value == "" && q.optional:
			return nil
		case value == "":
			return errors.New("an answer is needed here")
		case q.check == nil:
			return nil
		}

		return q.check(value)
	}
}

// options returns a question's options as huh's. The plain questions number
// them, and huh writes a number as wide as it is, so from ten options on the
// names would start one column further along. The label of a shorter number
// starts with the spaces that line it up.
func (p *prompter) options(options []option) []huh.Option[string] {
	width := len(strconv.Itoa(len(options)))

	out := make([]huh.Option[string], 0, len(options))
	for n, o := range options {
		label := o.label
		if p.accessible {
			label = strings.Repeat(" ", width-len(strconv.Itoa(n+1))) + label
		}

		out = append(out, huh.NewOption(label, o.value))
	}

	return out
}

// lineReader hands out its reader a line at a time, as a terminal does. huh
// reads each plain answer through a buffer of its own, which would take the
// answers after it along from a reader that gives more than a line.
type lineReader struct {
	r io.Reader
	// partial counts the bytes of a line that has not ended yet.
	partial int
	// starved is set once a read found the input at its end with no line
	// begun: a question was asked and nothing answered it.
	starved bool
}

func (l *lineReader) Read(p []byte) (int, error) {
	n := 0

	for n < len(p) {
		m, err := l.r.Read(p[n : n+1])
		n += m
		l.partial += m

		if err != nil {
			return l.ended(p, n, err)
		}

		if m > 0 && p[n-1] == '\n' {
			l.partial = 0

			break
		}
	}

	return n, nil
}

// ended is the read that found the input at its end, or broken. huh stops
// reading there and takes the answer it read last, one it just refused
// included, and a choice then picks an option that is not there. So the
// error waits behind a line huh checks as an answer: the line break that the
// last line lacks, and then one empty line, which sets starved and so ends
// the questions.
func (l *lineReader) ended(p []byte, n int, err error) (int, error) {
	switch {
	case n == len(p):
		// No room for the line break: the next read finds the end again.
		return n, nil
	case l.partial > 0:
		l.partial = 0
	case !l.starved:
		l.starved = true
	default:
		return n, err
	}

	p[n] = '\n'

	return n + 1, nil
}

// labels lines the options up: each name, padded to the longest, and what
// it is.
func labels(names, descriptions []string) []string {
	width := 0
	for _, name := range names {
		width = max(width, len(name))
	}

	out := make([]string, 0, len(names))

	for n, name := range names {
		if descriptions[n] == "" {
			out = append(out, name)

			continue
		}

		out = append(out, name+strings.Repeat(" ", width-len(name)+2)+descriptions[n])
	}

	return out
}
