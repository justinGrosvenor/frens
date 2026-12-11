package link

import (
	"errors"
	"fmt"
	"os"
)

// Config selects and configures a control plane. With no Backend and no CoreURL it
// selects the null binding, so frens standalone needs no setup.
//
// Token is a secret: it is read from the environment in the lead's own process and
// must never be framed into a fren's pane or logged. Keep names, not values, in any
// diagnostic output.
type Config struct {
	Backend string // FRENS_LINK: "local" selects the local reference adapter; "" or "ostra" use CoreURL
	CoreURL string // OSTRA_CORE_URL, e.g. http://localhost:8787
	Token   string // OSTRA_TOKEN (secret)
}

// Env var names for the link configuration.
const (
	EnvBackend = "FRENS_LINK"
	EnvCoreURL = "OSTRA_CORE_URL"
	EnvToken   = "OSTRA_TOKEN"
)

// FromEnv reads the link configuration from the environment.
func FromEnv() Config {
	return Config{
		Backend: os.Getenv(EnvBackend),
		CoreURL: os.Getenv(EnvCoreURL),
		Token:   os.Getenv(EnvToken),
	}
}

// ErrAdapterNotWired marks a plane that is configured but whose adapter is not built
// yet. M0 ships the generic surface and the null binding; the ostra adapter plugs in
// here at M1, once ostra's core API (event stream, steer/take-over, shared-memory
// endpoint and external-client auth) is specced. See
// ~/frens-notes/ostra-integration-plan.md, "open questions for the author".
var ErrAdapterNotWired = errors.New(
	EnvCoreURL + " is set, but no control-plane adapter is wired yet (ostra adapter lands in M1)")

// Select returns the control plane for c. FRENS_LINK=local selects the local
// reference adapter (a working shared brain, no fleet). Otherwise an empty CoreURL
// returns the null binding (frens standalone), and a set CoreURL will return the
// ostra adapter once M1 lands; until then it reports ErrAdapterNotWired honestly
// rather than pretending to connect. This is the single seam M1 fills in: callers
// never change.
func Select(c Config) (ControlPlane, error) {
	switch c.Backend {
	case LocalName:
		return Local()
	case "", "ostra":
		if c.CoreURL == "" {
			return Null(), nil
		}
		return nil, ErrAdapterNotWired
	default:
		return nil, fmt.Errorf("unknown %s=%q (want %q or \"ostra\")", EnvBackend, c.Backend, LocalName)
	}
}
