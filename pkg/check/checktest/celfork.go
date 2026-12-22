package checktest

import "runtime/debug"

// The CEL library that the host evaluates with. It is that of the replace line of this module's go.mod.
const (
	celModule   = "cel.dev/cel-go"
	forkModule  = "github.com/omniviewdev/cel-go"
	forkVersion = "v0.33.2-0.20261028172556-d7bb038d8c7b"
)

// forkProblem says why a build may not evaluate as the host does, or is empty. A replace line holds only in the
// module that is built, so a plugin must write the host's own.
func forkProblem(info *debug.BuildInfo, ok bool) string {
	if ok {
		for _, dep := range info.Deps {
			if dep.Path == celModule && dep.Replace != nil && dep.Replace.Path == forkModule &&
				dep.Replace.Version == forkVersion {
				return ""
			}
		}
	}
	return "checks evaluate as the host does only with its CEL library: add to go.mod the line replace " +
		celModule + " => " + forkModule + " " + forkVersion
}
