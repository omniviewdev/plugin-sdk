package plugin

import (
	"testing"

	"github.com/stretchr/testify/assert"
)

// A key that is left out is said once for each kind and reader, however often it is read.
func TestAKindThatIsLeftOutIsSaidOnce(t *testing.T) {
	var said []string
	previous := sayKindLeftOut
	sayKindLeftOut = func(kind, reads string) { said = append(said, kind+"|"+reads) }
	defer func() { sayKindLeftOut = previous }()
	saidKinds.Clear()

	old := linkKinds{every: false, later: ""}
	other := linkKinds{every: false, later: "git.commit"}
	for range 3 {
		assert.False(t, old.reads("git.commit"))
		assert.True(t, other.reads("git.commit"))
		assert.False(t, other.reads("git.repository"))
		assert.True(t, old.reads("aws.arn"))
		assert.True(t, old.reads("acme.serial"))
	}
	assert.Equal(t, []string{"git.commit|", "git.repository|git.commit"}, said)
}
