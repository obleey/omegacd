package domain

// Allow is one entry of an Agent's agent.allow (Q568): what the Applications it names ("*": every one on the Host)
// may use beyond their own folder. The Host's own settings hold it, where the Control Plane can't change it.
type Allow struct {
	Apps           []string `json:"apps" yaml:"apps,flow"`
	Socket         bool     `json:"socket,omitempty" yaml:"socket,omitempty"`
	Privileged     bool     `json:"privileged,omitempty" yaml:"privileged,omitempty"`
	Containers     bool     `json:"containers,omitempty" yaml:"containers,omitempty"`
	Capabilities   []string `json:"capabilities,omitempty" yaml:"capabilities,omitempty"`
	Devices        []string `json:"devices,omitempty" yaml:"devices,omitempty"`
	HostNamespaces []string `json:"hostNamespaces,omitempty" yaml:"hostNamespaces,omitempty"`
	Binds          []string `json:"binds,omitempty" yaml:"binds,omitempty"`
	Volumes        []string `json:"volumes,omitempty" yaml:"volumes,omitempty"`
	Networks       []string `json:"networks,omitempty" yaml:"networks,omitempty"`
}
