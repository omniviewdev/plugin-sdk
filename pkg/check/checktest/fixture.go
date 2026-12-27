package checktest

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"reflect"
	"slices"
	"strconv"
	"strings"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/omniviewdev/plugin-sdk/pkg/check"
	resourcev2 "github.com/omniviewdev/plugin-sdk/pkg/resource/v2"
)

// maxFixtureBytes is the most bytes of one fixture file.
const maxFixtureBytes = 4 << 20

// fixture is one fixture file.
type fixture struct {
	// Types are the declarations of the resource types of the subjects, as a catalog holds them.
	Types []json.RawMessage `json:"types"`
	// Now is the time of every evaluation.
	Now *time.Time `json:"now"`
	// Params override the params of a check, by its id.
	Params   map[string]map[string]json.RawMessage `json:"params"`
	Subjects []subject                             `json:"subjects"`
	Expect   []expectation                         `json:"expect"`
}

type subject struct {
	ID   string `json:"id"`
	Type string `json:"type"`
	// Provider is the provider of the object, and the owner of the checks when it is left out.
	Provider  string  `json:"provider"`
	Address   address `json:"address"`
	Sensitive bool    `json:"sensitive"`
	// Facts are the facts of the object. name, type and those of its scope are filled in where left out.
	Facts    map[string]resourcev2.FactValue `json:"facts"`
	Body     json.RawMessage                 `json:"body"`
	Bindings map[string]binding              `json:"bindings"`
	// Fired are the names of the parts that have an open finding, by check id.
	Fired map[string][]string `json:"fired"`
}

type address struct {
	ID    string            `json:"id"`
	Scope map[string]string `json:"scope"`
}

// binding is what a subject gives for one binding: a status that says why it cannot be read, or the member of its
// kind.
type binding struct {
	Status   check.Reason           `json:"status"`
	Related  []relatedNode          `json:"related"`
	Changes  []check.HistoryChange  `json:"changes"`
	Count    int                    `json:"count"`
	Versions []check.HistoryVersion `json:"versions"`
	Metric   *check.MetricValue     `json:"metric"`
	Events   []check.EventValue     `json:"events"`
	Findings []check.FindingValue   `json:"findings"`
	Detector json.RawMessage        `json:"detector"`
}

// relatedNode is a related object. Subject names the subject of the fixture that it is, if it is one, which is
// what a link is made to.
type relatedNode struct {
	check.RelatedNode
	Subject string `json:"subject"`
}

type expectation struct {
	Subject  string                     `json:"subject"`
	Check    string                     `json:"check"`
	Part     string                     `json:"part"`
	Outcome  check.Outcome              `json:"outcome"`
	Reason   check.Reason               `json:"reason"`
	Message  *string                    `json:"message"`
	Evidence map[string]json.RawMessage `json:"evidence"`
	// NoEvidence are the items of evidence that have no value, and why.
	NoEvidence  map[string]check.Reason `json:"no_evidence"`
	Reasons     []string                `json:"reasons"`
	Fingerprint string                  `json:"fingerprint"`
	Links       *[]expectedLink         `json:"links"`
}

// expectedLink is the other end of a link of a finding.
type expectedLink struct {
	Kind    string `json:"kind"`
	Subject string `json:"subject"`
	Check   string `json:"check"`
	Part    string `json:"part"`
}

// readFixture reads a fixture file under root. Its errors quote the file: a fixture is the author's own.
func readFixture(root *os.Root, path string) (*fixture, error) {
	file, err := root.Open(path)
	if err != nil {
		return nil, err
	}
	data, err := io.ReadAll(io.LimitReader(file, maxFixtureBytes+1))
	if closeErr := file.Close(); err == nil {
		err = closeErr
	}
	if err != nil {
		return nil, err
	}
	if len(data) > maxFixtureBytes {
		return nil, fmt.Errorf("a fixture is at most %d bytes", maxFixtureBytes)
	}
	// Every document is read, so that nothing after the first goes unjudged.
	documents := yaml.NewDecoder(bytes.NewReader(data))
	var tree, more any
	if err = documents.Decode(&tree); err != nil && !errors.Is(err, io.EOF) {
		return nil, err
	}
	if !errors.Is(documents.Decode(&more), io.EOF) {
		return nil, errors.New("a fixture is one document")
	}
	tree = asJSON(tree)
	if err = members(tree, reflect.TypeFor[fixture](), ""); err != nil {
		return nil, err
	}
	encoded, err := json.Marshal(tree)
	if err != nil {
		return nil, err
	}
	out := new(fixture)
	return out, json.Unmarshal(encoded, out)
}

// asJSON keeps a number with a fraction a number with a fraction, which JSON would otherwise write whole.
func asJSON(value any) any {
	switch value := value.(type) {
	case map[string]any:
		for key, member := range value {
			value[key] = asJSON(member)
		}
	case []any:
		for i, element := range value {
			value[i] = asJSON(element)
		}
	case float64:
		if value == math.Trunc(value) && !math.IsInf(value, 0) {
			return json.RawMessage(strconv.FormatFloat(value, 'f', 1, 64))
		}
	}
	return value
}

// members refuses a member that the type of its object does not have, spelled as it is declared: JSON alone
// would take one of another case, and name no path to one it does not know.
func members(value any, of reflect.Type, path string) error {
	if of.Kind() == reflect.Pointer {
		of = of.Elem()
	}
	// A type that reads itself answers for its own members.
	if value == nil || reflect.PointerTo(of).Implements(reflect.TypeFor[json.Unmarshaler]()) {
		return nil
	}
	switch value := value.(type) {
	case map[string]any:
		return objectMembers(value, of, path)
	case []any:
		if of.Kind() != reflect.Slice {
			return nil
		}
		for i, element := range value {
			if err := members(element, of.Elem(), path+"["+strconv.Itoa(i)+"]"); err != nil {
				return err
			}
		}
	}
	return nil
}

func objectMembers(value map[string]any, of reflect.Type, path string) error {
	var fields map[string]reflect.Type
	switch of.Kind() { //nolint:exhaustive // No other kind holds an object.
	case reflect.Struct:
		fields = make(map[string]reflect.Type)
		for _, field := range reflect.VisibleFields(of) {
			if name, _, _ := strings.Cut(field.Tag.Get("json"), ","); name != "" && !field.Anonymous {
				fields[name] = field.Type
			}
		}
	case reflect.Map:
	default:
		return nil
	}
	for _, key := range slices.Sorted(maps.Keys(value)) {
		at := strings.TrimPrefix(path+"."+key, ".")
		var member reflect.Type
		if fields == nil {
			member = of.Elem()
		} else if member = fields[key]; member == nil {
			return errors.New(at + ": unknown member")
		}
		if err := members(value[key], member, at); err != nil {
			return err
		}
	}
	return nil
}

// strictType decodes one declaration of a type, which refuses what a catalog refuses.
func strictType(data json.RawMessage) (resourcev2.ResourceType, error) {
	var out resourcev2.ResourceType
	err := json.NewDecoder(bytes.NewReader(data)).Decode(&out)
	return out, err
}
