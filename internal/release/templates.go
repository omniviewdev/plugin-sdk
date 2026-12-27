package release

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"strings"
	"time"
)

// A release names, in the templates that ov plugin new writes from, the newest Omniview packages of their line, so that
// a new plugin of the released ov does not start behind.

const (
	// templatePins is the package.json of the UI template.
	templatePins = "templates/ui/ui/package.json"

	// npmDeadline is how long npm has to answer for one package.
	npmDeadline = time.Minute
	// maxNPMOutput bounds what is read of an answer: the dist-tags of a package are far smaller.
	maxNPMOutput = 64 << 10

	// The dist-tags that a line of the packages is published under.
	lineStable  = "latest"
	lineNightly = "nightly"
)

// firstStableLine is the first stable release of the packages that holds what the template uses. Until all three have
// it under latest, the template follows the nightly line.
//
//nolint:gochecknoglobals,mnd // A fixed version.
var firstStableLine = version{major: 0, minor: 37, patch: 0}

// pinnedPackages are the packages that the template pins at one version.
//
//nolint:gochecknoglobals // A fixed list.
var pinnedPackages = []string{"@omniviewdev/kit", "@omniviewdev/runtime", "@omniviewdev/vite-plugin"}

// pins is what a release has to do about the pins of the template.
type pins struct {
	line    string
	version string
	// old names the pins that are not version, as package@pin; empty when the template is up to date.
	old []string
	// updated is the package.json with every pin at version, and mode the mode of the file.
	updated []byte
	mode    os.FileMode
}

// checkPins reads the pins of the template and asks npm for the newest version of their line. Whatever cannot be
// known is a refusal: a release never guesses that the template is up to date.
func checkPins(ctx context.Context, opts Options, tools ProtoTools) (pins, error) {
	line, newest, err := newestLine(ctx, opts.Dir, tools)
	if err != nil {
		return pins{}, err
	}
	tree, err := os.OpenRoot(opts.Dir)
	if err != nil {
		return pins{}, refuse(ReasonPins, "%s cannot be read", templatePins)
	}
	defer tree.Close()
	info, err := tree.Lstat(templatePins)
	if err != nil || !info.Mode().IsRegular() {
		return pins{}, refuse(ReasonPins, "%s is not there as a regular file", templatePins)
	}
	data, err := readBounded(tree, templatePins)
	if err != nil {
		return pins{}, err
	}
	found := pins{line: line, version: newest, updated: data, mode: info.Mode().Perm()}
	for _, name := range pinnedPackages {
		// The file is edited where the pin stands, so that nothing else of it changes.
		pin := regexp.MustCompile(`("` + regexp.QuoteMeta(name) + `":\s*")([^"]*)"`)
		matches := pin.FindAllSubmatch(found.updated, -1)
		if len(matches) != 1 {
			return pins{}, refuse(ReasonPins, "%s does not pin %s exactly once", templatePins, name)
		}
		if current := string(matches[0][2]); current != newest {
			found.old = append(found.old, name+"@"+current)
			found.updated = pin.ReplaceAll(found.updated, []byte("${1}"+newest+`"`))
		}
	}
	return found, nil
}

// newestLine is the line that the template follows, latest once all three packages have a stable release under it that
// is at least firstStableLine and nightly until then, and the version that all three have on that line.
func newestLine(ctx context.Context, dir string, tools ProtoTools) (string, string, error) {
	tags := make([]map[string]string, len(pinnedPackages))
	line := lineStable
	for i, name := range pinnedPackages {
		var err error
		if tags[i], err = distTags(ctx, dir, name, tools); err != nil {
			return "", "", refuse(ReasonPins, "the newest version of %s is not known: %v", name, err)
		}
		stable, ok := parseVersion(tags[i][lineStable])
		if !ok || len(stable.pre) > 0 || stable.compare(firstStableLine) < 0 {
			line = lineNightly
		}
	}
	newest := tags[0][line]
	answers := make([]string, len(pinnedPackages))
	same := true
	for i, name := range pinnedPackages {
		text := tags[i][line]
		// Only a version goes into the file.
		if _, ok := parseVersion(text); !ok || strings.HasPrefix(text, "v") {
			return "", "", refuse(ReasonPins, "the newest version of %s is not known: npm names none under %s", name, line)
		}
		answers[i], same = name+"@"+text, same && text == newest
	}
	if !same {
		return "", "", refuse(ReasonPins, "the three packages differ under %s on npm (%s): a publish may be under way",
			line, strings.Join(answers, ", "))
	}
	return line, newest, nil
}

// distTags is what npm view says are the dist-tags of a package.
func distTags(ctx context.Context, dir, name string, tools ProtoTools) (map[string]string, error) {
	if !tools.Found("npm") {
		return nil, errors.New("npm is not installed")
	}
	ctx, cancel := context.WithTimeout(ctx, npmDeadline)
	defer cancel()
	out := &bounded{limit: maxNPMOutput}
	// Warnings would stand in the output beside the answer.
	if err := tools.Run(ctx, dir, out, "npm", "view", name, "dist-tags", "--json", "--loglevel=error"); err != nil {
		return nil, errors.New("npm view failed: " + err.Error())
	}
	start := strings.IndexByte(out.held.String(), '{')
	var tags map[string]string
	if start < 0 || json.NewDecoder(strings.NewReader(out.held.String()[start:])).Decode(&tags) != nil {
		return nil, errors.New("npm view gave no dist-tags")
	}
	return tags, nil
}

// bounded keeps what is written to it up to its limit and refuses more.
type bounded struct {
	held  strings.Builder
	limit int
}

func (b *bounded) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.held.Len() {
		return 0, io.ErrShortWrite
	}
	return b.held.Write(p)
}
