package release

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"os"
	"regexp"
	"slices"
	"strings"
	"time"

	"github.com/omniviewdev/plugin-sdk/internal/childproc"
)

// The templates that ov plugin new writes from name a version of the Omniview packages. A release is refused when the
// version that it will have would give a new plugin something broken: it is not on npm, it is old, or the newest app
// build does not fit what a plugin made with it uses. Being behind the newest version is only said: the packages are
// published daily.

const (
	// runWrite is the advice to a dry run that finds the pin too old.
	runWrite = ": run with --write and merge it"
	// templatePins is the package.json of the UI template.
	templatePins = "templates/ui/ui/package.json"
	// templateCheck makes a plugin from the template, builds it and, with --app, asks whether an app build fits it.
	templateCheck = "hack/templates-check.sh"

	day = 24 * time.Hour
	// maxPinAge is how old the version that the template pins may be.
	maxPinAge = 30 * day
	// npmDeadline is how long npm has to answer for one package, and fitDeadline how long the check of the template
	// has, which installs and builds a plugin.
	npmDeadline = time.Minute
	fitDeadline = 10 * time.Minute
	// maxNPMOutput bounds what is read of an answer: the list of the versions of a package grows with every publish.
	maxNPMOutput = 16 << 20
	// maxFitOutput is how much of the end of a failed check is shown.
	maxFitOutput = 4 << 10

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

// runtimePackage is the one that holds the contract index of the app build it was published with.
const runtimePackage = "@omniviewdev/runtime"

// pins is what a release says and does about the version that the template pins.
type pins struct {
	// version is the one the template pins once the release has done what it does: with --write, the newest.
	version string
	// old names the pins that --write replaces, as package@pin.
	old []string
	// note says how the pin stands to the newest of its line, when they differ.
	note string
	// app is the version of the runtime whose app build the template was checked against.
	app string
	// updated is the package.json with every pin at version, and mode the mode of the file.
	updated []byte
	mode    os.FileMode
}

// checkPins reads the version that the template pins, asks npm about it and checks a plugin made with it against the
// newest app build. Whatever cannot be known of the pin that the release will have is a refusal.
//
// --write is part of every release, since it writes the CHANGELOG: a newest version that cannot be used never stops
// it. The pin that is there is kept, and judged as a dry run judges it.
func checkPins(ctx context.Context, opts Options, tools ProtoTools) (pins, error) {
	found, pinned, err := readPins(opts.Dir)
	if err != nil {
		return pins{}, err
	}
	published := make([]npmPackage, len(pinnedPackages))
	for i, name := range pinnedPackages {
		if published[i], err = npmView(ctx, opts.Dir, name, tools); err != nil {
			return pins{}, refuse(ReasonPins, "what npm holds of %s is not known: %v", name, err)
		}
	}
	line, newest, differ := newestLine(published)
	// The newest app build of the line is the one that the newest runtime was published with.
	found.app = published[slices.Index(pinnedPackages, runtimePackage)].Tags[line]
	if _, ok := parseVersion(found.app); !ok {
		return pins{}, refuse(ReasonPins, "npm names no %s of %s to check the template against", line, runtimePackage)
	}
	now := opts.Now
	if now.IsZero() {
		now = time.Now()
	}

	found.version = pinned
	kept := ""
	if opts.Write && differ == "" && newest != pinned {
		moved := found
		moved.version = newest
		moved.move(pinned)
		err = judgePin(ctx, opts.Dir, moved, published, now, tools)
		if err == nil {
			return moved, nil
		}
		var refused *RefusalError
		if !errors.As(err, &refused) {
			return pins{}, err
		}
		// The first line says what is wrong; what follows it is the output of the check.
		kept, _, _ = strings.Cut(refused.Message, "\n")
		kept = strings.TrimSuffix(kept, ":")
	}
	if err = judgePin(ctx, opts.Dir, found, published, now, tools); err != nil {
		var refused *RefusalError
		if kept == "" || !errors.As(err, &refused) {
			return pins{}, err
		}
		// This is the --write that the pin's own message asks for: what stopped it moving is the thing to say.
		return pins{}, refuse(ReasonPins, "%s; and the newest of the line cannot be used either: %s",
			strings.TrimSuffix(refused.Message, runWrite), strings.TrimPrefix(kept, "--write keeps the pin: "))
	}

	switch {
	case kept != "":
		found.note = "--write keeps the pin: " + kept
	case differ != "" && opts.Write:
		found.note = "--write keeps the pin: " + differ
	case differ != "":
		found.note = differ
	case newest == pinned:
	case older(newest, pinned):
		found.note = "the " + line + " tag of npm names the older " + newest + " (--write goes back to it)"
	default:
		found.note = "the newest of the " + line + " line is " + newest + " (--write moves the template to it)"
	}
	return found, nil
}

// judgePin refuses a version of the pin that is not on npm, is too old, or gives a plugin that the newest app build
// does not fit.
func judgePin(ctx context.Context, dir string, template pins, published []npmPackage, now time.Time,
	tools ProtoTools,
) error {
	for i, name := range pinnedPackages {
		if !slices.Contains(published[i].Versions, template.version) {
			return refuse(ReasonPins, "%s@%s, which the template would pin, is not on npm", name, template.version)
		}
		since, known := published[i].Time[template.version]
		switch {
		case !known:
			return refuse(ReasonPins, "npm does not say when %s@%s was published", name, template.version)
		case now.Sub(since) > maxPinAge:
			return refuse(ReasonPins, "%s@%s, published %s, is more than %d days old"+runWrite,
				name, template.version, since.UTC().Format(time.DateOnly), int(maxPinAge/day))
		}
	}
	return checkFit(ctx, dir, template, tools)
}

// readPins reads the package.json of the template and the one version that it pins the three packages at.
func readPins(dir string) (pins, string, error) {
	tree, err := os.OpenRoot(dir)
	if err != nil {
		return pins{}, "", refuse(ReasonPins, "%s cannot be read", templatePins)
	}
	defer tree.Close()
	info, err := tree.Lstat(templatePins)
	if err != nil || !info.Mode().IsRegular() {
		return pins{}, "", refuse(ReasonPins, "%s is not there as a regular file", templatePins)
	}
	data, err := readBounded(tree, templatePins)
	if err != nil {
		return pins{}, "", err
	}
	pinned := ""
	for _, name := range pinnedPackages {
		matches := pinOf(name).FindAllSubmatch(data, -1)
		if len(matches) != 1 {
			return pins{}, "", refuse(ReasonPins, "%s does not pin %s exactly once", templatePins, name)
		}
		current := string(matches[0][2])
		if _, ok := parseVersion(current); !ok || strings.HasPrefix(current, "v") || pinned != "" && current != pinned {
			return pins{}, "", refuse(ReasonPins, "%s does not pin the three packages at one exact version", templatePins)
		}
		pinned = current
	}
	return pins{updated: data, mode: info.Mode().Perm()}, pinned, nil
}

// pinOf finds the pin of a package where it stands, so that the file is edited and nothing else of it changes.
func pinOf(name string) *regexp.Regexp {
	return regexp.MustCompile(`("` + regexp.QuoteMeta(name) + `":\s*")([^"]*)"`)
}

// move puts version in the place of pinned in the file, and remembers what it replaced.
func (p *pins) move(pinned string) {
	if p.version == pinned {
		return
	}
	for _, name := range pinnedPackages {
		p.old = append(p.old, name+"@"+pinned)
		p.updated = pinOf(name).ReplaceAll(p.updated, []byte("${1}"+p.version+`"`))
	}
}

// older is whether the version a is below b. Both were read as versions.
func older(a, b string) bool {
	first, _ := parseVersion(a)
	second, _ := parseVersion(b)
	return first.compare(second) < 0
}

// newestLine is the line that the template follows, latest once all three packages have a stable release under it that
// is at least firstStableLine and nightly until then, and the version that all three have on that line. When they do
// not have one there, the third answer says so and the version is empty.
func newestLine(published []npmPackage) (string, string, string) {
	line := lineStable
	for _, p := range published {
		stable, ok := parseVersion(p.Tags[lineStable])
		if !ok || len(stable.pre) > 0 || stable.compare(firstStableLine) < 0 {
			line = lineNightly
		}
	}
	newest := published[0].Tags[line]
	answers := make([]string, len(published))
	same := true
	for i, p := range published {
		text := p.Tags[line]
		// Only a version goes into the file.
		if _, ok := parseVersion(text); !ok || strings.HasPrefix(text, "v") {
			return line, "", "npm names no version of " + pinnedPackages[i] + " under " + line
		}
		answers[i], same = pinnedPackages[i]+"@"+text, same && text == newest
	}
	if !same {
		return line, "", "the three packages differ under " + line + " on npm (" + strings.Join(answers, ", ") +
			"): a publish may be under way"
	}
	return line, newest, ""
}

// npmPackage is what npm view says of a package.
type npmPackage struct {
	Tags     map[string]string    `json:"dist-tags"`
	Versions []string             `json:"versions"`
	Time     map[string]time.Time `json:"time"`
}

func npmView(ctx context.Context, dir, name string, tools ProtoTools) (npmPackage, error) {
	var none npmPackage
	if !tools.Found("npm") {
		return none, errors.New("npm is not installed")
	}
	ctx, cancel := context.WithTimeout(ctx, npmDeadline)
	defer cancel()
	out := &bounded{limit: maxNPMOutput}
	// Warnings would stand in the output beside the answer.
	err := tools.Run(ctx, dir, out, "npm", "view", name, "dist-tags", "versions", "time", "--json", "--loglevel=error")
	if err != nil {
		return none, errors.New("npm view failed: " + err.Error())
	}
	answer := out.held.String()
	start := strings.IndexByte(answer, '{')
	var found npmPackage
	if start < 0 || json.NewDecoder(strings.NewReader(answer[start:])).Decode(&found) != nil || found.Tags == nil {
		return none, errors.New("npm view gave no answer that can be read")
	}
	return found, nil
}

// checkFit makes a plugin from the template at the version of the release and asks whether the app build of the newest
// runtime has everything that the plugin uses.
func checkFit(ctx context.Context, dir string, template pins, tools ProtoTools) error {
	ctx, cancel := context.WithTimeout(ctx, fitDeadline)
	defer cancel()
	args := []string{templateCheck, "--app", template.app}
	if len(template.old) > 0 {
		args = append(args, "--pins", template.version)
	}
	out := &childproc.Tail{Limit: maxFitOutput}
	if err := tools.Run(ctx, dir, out, "bash", args...); err != nil {
		return refuse(ReasonPins,
			"a plugin made from the template with %s does not install, build or fit the app build of %s@%s (%v):\n%s",
			template.version, runtimePackage, template.app, err, out.Bytes())
	}
	return nil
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
