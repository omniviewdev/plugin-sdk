package signals

import "time"

// Caps on data from a plugin, which is untrusted. The builder trims or repairs what it may and says so in the
// frame's Truncated. Validate refuses what a plugin that does not use the builder sends. Every cap of a single
// frame has a row in the cap table test, so a cap added here is covered by adding a row there.
const (
	// MaxLabels bounds the labels of a field and of a log source. It is the plan's cap and logs v2's MaxSourceLabels.
	MaxLabels = 16
	// MaxLabelKeyBytes bounds the key of a label of a field. It is the plan's cap.
	MaxLabelKeyBytes = 128
	// MaxLabelValueBytes bounds the value of a label of a field. It is the plan's cap.
	MaxLabelValueBytes = 1 << 10

	// MaxSourceLabelKeyBytes bounds the key of a label of a log source. It is logs v2's MaxSourceLabelKeyBytes.
	MaxSourceLabelKeyBytes = 64
	// MaxSourceLabelValueBytes bounds the value of a label of a log source. It is logs v2's MaxSourceLabelValueBytes.
	MaxSourceLabelValueBytes = 512
	// MaxSourceIDBytes bounds the id of a log source. It is logs v2's MaxSourceIDBytes.
	MaxSourceIDBytes = 1 << 10

	// MaxStringBytes bounds one value of a string column, a log body excepted. It is the plan's cap, and a longer
	// value is cut with a marker.
	MaxStringBytes = 64 << 10
	// MaxLogBodyBytes bounds one log body. It is the plan's cap and logs v2's limit of a line, and the SDK's log
	// reader splits a longer line into pieces before a frame holds it.
	MaxLogBodyBytes = 1 << 20

	// MaxTableEntries bounds the entries of a table of a frame, the subjects and the log sources. It is the plan's cap.
	// A log source table never fails a session for its length, and the cap here bounds one frame's entries only.
	MaxTableEntries = 4096
	// MaxResponseBytes bounds what one frame holds, as Size counts it. It is the plan's cap for one response.
	MaxResponseBytes = 4 << 20

	// MaxSubjects bounds the rows of a numeric frame, which has one for each subject, and the subjects of a query. It
	// is the finite limit MaxFiniteTargets of the metric package.
	MaxSubjects = 256
	// MaxSignals bounds the signals of a query, and so of one response. It is the finite limit MaxFiniteMetrics of the
	// metric package. A response is more than one frame, so a frame has no use of it, and QueryRequest.Validate checks it.
	MaxSignals = 32
	// MaxPoints bounds the rows of a series frame. It is the finite limit MaxFinitePoints of the metric package.
	MaxPoints = 10000
	// MaxRows bounds the rows of a frame of any kind. It is the finite point limit. A headless log read is at most
	// 2,000 lines a page, far under it.
	MaxRows = 10000

	// MaxSeriesPerSubject bounds the series of one subject and signal. It is the plan's cap. A series is a frame and
	// the cap counts across frames, so admission counts it, and Validate does not.
	MaxSeriesPerSubject = 64
	// MaxClockSkew is how far ahead of the host's clock a source time is accepted as it is. It is the plan's cap.
	// Admission applies it with the host's clock, so Validate does not, and a logs frame skips the check for a line.
	MaxClockSkew = 30 * time.Second

	// MaxMessageBytes bounds the message of a frame whose status is not ok. It is logs v2's MaxReasonBytes.
	MaxMessageBytes = 256
	// MaxDisplayBytes bounds the display name of a field. It is logs v2's MaxDisplayLabelBytes.
	MaxDisplayBytes = 256
	// MaxNameBytes bounds the name of a field, which is the id of a signal for a value field. It is this package's
	// own cap.
	MaxNameBytes = 128
	// MaxIDBytes bounds the ids of a frame's source and of the plugin of a subject. It is this package's own cap, and
	// the one of MaxSourceIDBytes.
	MaxIDBytes = 1 << 10

	// MaxDescriptors bounds the descriptors of a catalog. It is the plan's cap.
	MaxDescriptors = 256
	// MaxCatalogBytes bounds what a catalog holds, as Catalog.Size counts it. It is the plan's cap.
	MaxCatalogBytes = 64 << 10
	// MaxTargets bounds the targets of the subjects that one descriptor applies to. It is this package's own cap.
	MaxTargets = 32
	// MaxRecipeExpressionBytes bounds the expression of a recipe. It is the plan's cap.
	MaxRecipeExpressionBytes = 4 << 10
	// MaxRecipeParams bounds the params of a recipe. It is the plan's cap.
	MaxRecipeParams = 16
	// MaxRecipes bounds the recipes that a query carries. It is the plan's cap. A request that a client of this SDK
	// sends holds one recipe for a signal at most, so no more than MaxSignals (QueryRequest.ValidatePublished).
	MaxRecipes = 64
	// MaxRecipesBytes bounds the recipes that a query carries, as Recipe.Size counts them. It is the plan's cap.
	MaxRecipesBytes = 64 << 10
	// MaxCursorBytes bounds the cursor of a provider, in a request and in a response. It is the plan's cap.
	MaxCursorBytes = 1 << 10
	// MaxInterval bounds the minimum interval of a descriptor and the sample age of a current read: a day. It is this
	// package's own cap.
	MaxInterval = 24 * time.Hour
	// MaxDeadline bounds the deadline of a query, which the host sets to 5 seconds for a metric read and 30 for a logs
	// read. It is this package's own cap.
	MaxDeadline = time.Minute

	// MaxSafeInt is the largest int or time a frame holds, and its negative is the smallest: the largest integer that
	// a JavaScript number holds exactly, 2^53-1. A value beyond it is refused and never turned into a string, so that
	// the window needs no big integers. Microseconds reach it in the year 2255.
	MaxSafeInt = 1<<53 - 1
)
