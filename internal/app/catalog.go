package app

type FlagSpec struct {
	Name        string `json:"name"`
	Shorthand   string `json:"shorthand,omitempty"`
	Type        string `json:"type"`
	Default     string `json:"default,omitempty"`
	Description string `json:"description"`
}

type CommandSpec struct {
	Path      string     `json:"path"`
	Use       string     `json:"use"`
	Aliases   []string   `json:"aliases,omitempty"`
	Short     string     `json:"short"`
	Example   string     `json:"example,omitempty"`
	Phase     string     `json:"phase,omitempty"`
	Available bool       `json:"available"`
	Flags     []FlagSpec `json:"flags,omitempty"`
}

type CommandCatalog struct {
	Version  string        `json:"version"`
	Commands []CommandSpec `json:"commands"`
}
