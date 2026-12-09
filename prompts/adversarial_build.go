//go:build adversarialprompts

package prompts

import "embed"

// AdversarialVersion names the inverted prompt set of the HT37 test build.
const AdversarialVersion = "adversarial"

//go:embed adversarial/*.txt
var adversarialFiles embed.FS

func init() { testSets[AdversarialVersion] = adversarialFiles }
