package check

const (
	// SurfaceCheckPack is the surface of the pack format: the schema of a pack, the kinds of binding it uses and the
	// features of the check format. A host that offers the surface reads every pack that the surface's items name.
	SurfaceCheckPack = "host/check-pack@1"
	// SurfaceCheckFacts is the surface of the facts that a check reads from the subject. Each item names one fact.
	SurfaceCheckFacts = "host/check-facts@1"
	// SurfaceAction is the surface of the actions that a fix calls. Each item names one action.
	SurfaceAction = "host/action@1"
)

// Use is what a set of packs asks of one surface: the surface, and the items of it that the packs use, as the keys of
// the surface, such as binding:related. The items of a use are computed from the packs and never written in one, so a
// surface can change how it names an item without a migration of any pack. A use holds no requirement level: the
// registry's index gives that.
type Use struct {
	// Surface is the id of the surface, as owner/name@major.
	Surface string `json:"surface"`
	// Items are the keys of the items of the surface that are used, sorted and with no repeat.
	Items []string `json:"items"`
}
