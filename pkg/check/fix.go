package check

// Fix is what a person, or an automation they allowed, can do about a finding of a check. It is either an action fix,
// which calls an action, or a manual fix, which shows steps and never runs. A fix declares no effect: the effect, the
// confirmation and whether the fix is available come from the descriptor of the action it calls, so a pack cannot make
// a destructive action look safe.
type Fix struct {
	// ID names the fix inside its check. A finding offers the fix as the pair of the check and this name.
	ID string `json:"id" yaml:"id"`
	// Title says what the fix does in a few words.
	Title string `json:"title,omitempty" yaml:"title,omitempty"`
	// Action is the action that an action fix calls. It is empty for a manual fix.
	Action *ActionRef `json:"action,omitempty" yaml:"action,omitempty"`
	// Target is where the action runs: self, or the name of a related binding of the check. It is self when empty.
	Target string `json:"target,omitempty" yaml:"target,omitempty"`
	// Params gives one CEL expression for each parameter of the action. The expressions read the evidence, the bindings
	// and the params of the check.
	Params map[string]string `json:"params,omitempty" yaml:"params,omitempty"`
	// Verify says how long the check has to clear after the fix ran.
	Verify *Verify `json:"verify,omitempty" yaml:"verify,omitempty"`
	// Rollback says how to undo the fix. It is required for a fix that is eligible for automation.
	Rollback *Rollback `json:"rollback,omitempty" yaml:"rollback,omitempty"`
	// Automation says whether a person may allow the fix to run without being asked. It is never when empty.
	Automation Automation `json:"automation,omitempty" yaml:"automation,omitempty"`
	// Steps is the Markdown file of a manual fix. It is a path from the plugin's folder, the one that holds
	// plugin.yaml, and not from the file of the check pack. It is empty for an action fix.
	Steps string `json:"steps,omitempty" yaml:"steps,omitempty"`
}

// ActionRef names an action of a plugin, or an action of the host when Plugin is omniview.
type ActionRef struct {
	// Plugin is the id of the plugin that registers the action, or omniview for an action of the host.
	Plugin string `json:"plugin" yaml:"plugin"`
	// ID is the id of the action. For an action of the host it is the whole id that ident.ParseHostActionID reads, such
	// as omniview/resource.delete.v1.
	ID string `json:"id" yaml:"id"`
}

// Verify says how long a check has to clear for a fix to count as having worked.
type Verify struct {
	// Within is a duration such as 10m.
	Within string `json:"within" yaml:"within"`
}

// Rollback says how to undo an action fix. It is an action that is bound from the evidence before the fix ran, or None
// with the reason that the fix cannot be undone.
type Rollback struct {
	// Action is the action that undoes the fix. It is empty when None is true.
	Action *ActionRef `json:"action,omitempty" yaml:"action,omitempty"`
	// Target is where the action runs, as for a fix.
	Target string `json:"target,omitempty" yaml:"target,omitempty"`
	// Params gives one CEL expression for each parameter of the action, as for a fix.
	Params map[string]string `json:"params,omitempty" yaml:"params,omitempty"`
	// None says that the fix cannot be undone. Reason then says why.
	None bool `json:"none,omitempty" yaml:"none,omitempty"`
	// Reason says why a fix cannot be undone. It is empty unless None is true.
	Reason string `json:"reason,omitempty" yaml:"reason,omitempty"`
}

// Automation says whether a fix may run without being asked, if a person allows it.
type Automation string

const (
	// AutomationNever is a fix that always waits for a person. It is the default.
	AutomationNever Automation = "never"
	// AutomationEligible is a fix that a person may allow to run on its own. It needs a rollback and a stable check.
	AutomationEligible Automation = "eligible"
)

// Valid reports whether a is one of the two settings, or empty, which means never.
func (a Automation) Valid() bool {
	return a == "" || a == AutomationNever || a == AutomationEligible
}
