package domain

// Dependencies says where a restore gets a runtime's dependencies.
type Dependencies string

const (
	// DependenciesLockfile: from their registries, at the versions the lock files and digests pin.
	DependenciesLockfile Dependencies = "lockfile"
	// DependenciesOffline: from the archive.
	DependenciesOffline Dependencies = "offline"
)

// Environment is what a runtime needs to build and run, in a form every
// adapter can read, unlike the runtime adapter's own metadata.
type Environment struct {
	Toolchains      []Toolchain      `yaml:"toolchains,omitempty"`
	PackageManagers []PackageManager `yaml:"package_managers,omitempty"`
	Images          []Image          `yaml:"images,omitempty"`
	Dependencies    Dependencies     `yaml:"dependencies"`
}

// Toolchain is a tool, such as node or python, at the version used.
type Toolchain struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
	// Source is the file that pinned the version, relative to the project;
	// empty if none did and the version is the one the machine had.
	Source string `yaml:"source,omitempty"`
}

type PackageManager struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version,omitempty"`
	// Lockfile is relative to the project; empty if the project has none.
	Lockfile string `yaml:"lockfile,omitempty"`
}

// Image is a container image a runtime runs.
type Image struct {
	Service   string `yaml:"service"`
	Reference string `yaml:"reference,omitempty"`
	// Digest is a registry reference pinning the image, empty if the
	// engine knew none, as for an image built locally.
	Digest string `yaml:"digest,omitempty"`
	// Included reports whether the archive holds the image.
	Included bool `yaml:"included"`
}

// Engine is the server a database or storage resource is served by.
type Engine struct {
	Name    string `yaml:"name"`
	Version string `yaml:"version"`
}

// Binding is a variable through which a runtime reaches a service. It holds
// no value: the target of a restore supplies one.
type Binding struct {
	Consumer ResourceID `yaml:"consumer"`
	Variable string     `yaml:"variable"`
	Service  ResourceID `yaml:"service"`
	// Database names one database of the service's server, if the variable
	// points to one.
	Database string `yaml:"database,omitempty"`
}

// SecretClass says where a restore takes the value of a secret variable.
type SecretClass string

const (
	// SecretBinding is the address of a service; the target supplies it.
	SecretBinding SecretClass = "binding"
	// SecretExternal is a credential for something outside the project.
	SecretExternal SecretClass = "external"
	// SecretData is a key the data was written with; it comes from the archive.
	SecretData SecretClass = "data"
	// SecretGenerated is a secret of the application that can be new.
	SecretGenerated SecretClass = "generated"
	// SecretSetting is not a secret but is kept with them.
	SecretSetting SecretClass = "setting"
)

// SecretVariable is a variable of a secret file, without its value. A file
// slopack cannot parse has one entry without a name.
type SecretVariable struct {
	Name  string      `yaml:"name,omitempty"`
	File  string      `yaml:"file"`
	Class SecretClass `yaml:"class"`
}
