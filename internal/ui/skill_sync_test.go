package ui

import (
	"bytes"
	"os"
	"testing"
)

// The skill ships twice because each copy sits inside a separate build
// context: this package embeds one and the site image copies the other.
// They must stay byte-identical.
func TestSkillMatchesSiteCopy(t *testing.T) {
	site, err := os.ReadFile("../../site/SKILL.md")
	if err != nil {
		t.Fatalf("read site/SKILL.md: %v", err)
	}
	if !bytes.Equal(SkillMD, site) {
		t.Fatal("internal/ui/SKILL.md and site/SKILL.md differ; copy one over the other")
	}
}
