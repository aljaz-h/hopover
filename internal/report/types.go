// Package report defines the JSON report written by `hopover scan`.
//
// The report never contains secret values: environment variables, .env
// entries and credentials appear as names only. Every item that later
// milestones may refer to carries a stable "id".
package report

const SchemaVersion = 1

type Report struct {
	SchemaVersion int    `json:"schema_version"`
	ToolVersion   string `json:"tool_version"`
	GeneratedAt   string `json:"generated_at"`

	Scan ScanInfo `json:"scan"`
	Host HostInfo `json:"host"`

	ComposeProjects     []ComposeProject     `json:"compose_projects"`
	UnmanagedContainers []UnmanagedContainer `json:"unmanaged_containers"`
	Volumes             []Volume             `json:"volumes"`
	Networks            []Network            `json:"networks"`
	Databases           Databases            `json:"databases"`
	NginxProxyManager   []NPMInstance        `json:"nginx_proxy_manager"`
	Jobs                []Job                `json:"jobs"`
	Scripts             []Script             `json:"scripts"`
	Backups             []Backup             `json:"backups"`
	Attention           []Attention          `json:"attention"`
}

type ScanInfo struct {
	Root          string    `json:"root"`
	Live          bool      `json:"live"`
	RunAsRoot     bool      `json:"run_as_root"`
	Sizes         bool      `json:"sizes_enabled"`
	SearchRoots   []string  `json:"search_roots"`
	Limits        Limits    `json:"limits"`
	Partial       []Partial `json:"partial"`
	Truncated     []string  `json:"truncated_walks,omitempty"`
	StockJobsSkip int       `json:"stock_jobs_ignored"`
}

type Limits struct {
	MaxDepth     int   `json:"max_depth"`
	MaxEntries   int   `json:"max_entries_per_root"`
	MaxFileBytes int64 `json:"max_file_bytes"`
}

// Partial says a section could not be fully collected, and why.
type Partial struct {
	Section string `json:"section"`
	Reason  string `json:"reason"`
}

type HostInfo struct {
	Hostname  string      `json:"hostname"`
	OS        OSInfo      `json:"os"`
	Arch      string      `json:"arch"`
	Kernel    string      `json:"kernel"`
	Docker    DockerInfo  `json:"docker"`
	Addresses []IfaceAddr `json:"addresses"`
	Ports     []Listener  `json:"listening_ports"`
	Disks     []Disk      `json:"disks"`
}

type OSInfo struct {
	ID       string `json:"id"`
	Version  string `json:"version"`
	Codename string `json:"codename,omitempty"`
	Pretty   string `json:"pretty"`
}

type DockerInfo struct {
	Available      bool   `json:"available"`
	Version        string `json:"version,omitempty"`
	ComposeVersion string `json:"compose_version,omitempty"`
}

type IfaceAddr struct {
	Interface string `json:"interface"`
	Family    string `json:"family"` // ipv4 | ipv6
	Address   string `json:"address"`
	Prefix    int    `json:"prefix"`
	Kind      string `json:"kind"` // public | private | cgnat
}

type Listener struct {
	Proto   string `json:"proto"`
	Address string `json:"address"`
	Port    int    `json:"port"`
	Process string `json:"process,omitempty"`
	Local   bool   `json:"local_only"` // bound to loopback only
}

type Disk struct {
	Filesystem string `json:"filesystem"`
	Type       string `json:"type"`
	MountPoint string `json:"mount_point"`
	TotalBytes int64  `json:"total_bytes"`
	UsedBytes  int64  `json:"used_bytes"`
	FreeBytes  int64  `json:"free_bytes"`
}

// ---- Docker / Compose -------------------------------------------------------

type ComposeProject struct {
	ID         string        `json:"id"`
	Name       string        `json:"name"`
	WorkingDir string        `json:"working_dir"`
	State      string        `json:"state"`         // running | partial | stopped
	ManagedBy  string        `json:"managed_by"`    // compose | portainer
	Discovered []string      `json:"discovered_by"` // docker-labels | filesystem
	Files      []ComposeFile `json:"files"`
	EnvFiles   []EnvFile     `json:"env_files"`
	Services   []Service     `json:"services"`
	Networks   []ProjectNet  `json:"networks"`
	Volumes    []string      `json:"volumes"` // ids of volumes ("volume:<name>")
	StartOrder []string      `json:"start_order"`
	Notes      []string      `json:"notes,omitempty"`
}

type ComposeFile struct {
	Path   string `json:"path"`
	Role   string `json:"role"` // base | override | variant
	Active bool   `json:"active"`
	Error  string `json:"error,omitempty"`
}

// EnvFile lists variable names only. Values are never stored.
type EnvFile struct {
	Path       string   `json:"path"`
	Exists     bool     `json:"exists"`
	Mode       string   `json:"mode,omitempty"`
	Keys       []string `json:"keys"`
	SecretKeys []string `json:"secret_keys"`
	UsedBy     []string `json:"used_by,omitempty"`
}

type Service struct {
	Name        string            `json:"name"`
	DependsOn   []string          `json:"depends_on"`
	Image       Image             `json:"image"`
	Containers  []ContainerRef    `json:"containers"`
	Mounts      []Mount           `json:"mounts"`
	Networks    []string          `json:"networks"`
	Ports       []string          `json:"ports"`
	EnvKeys     []string          `json:"env_keys"`
	SecretKeys  []string          `json:"secret_keys"`
	Profiles    []string          `json:"profiles,omitempty"`
	Labels      map[string]string `json:"labels,omitempty"`
	Healthcheck string            `json:"healthcheck,omitempty"`
	Command     string            `json:"command,omitempty"`
	Privileged  bool              `json:"privileged,omitempty"`
	NetworkMode string            `json:"network_mode,omitempty"`
	VersionEnv  map[string]string `json:"version_env,omitempty"` // whitelisted version markers only
}

type ContainerRef struct {
	Name          string `json:"name"`
	ID            string `json:"id"`
	State         string `json:"state"`
	Health        string `json:"health,omitempty"`
	StartedAt     string `json:"started_at,omitempty"`
	RestartPolicy string `json:"restart_policy,omitempty"`
}

type Image struct {
	Ref       string   `json:"ref"`          // as configured / running
	Source    string   `json:"source"`       // registry | local-build | unknown
	ID        string   `json:"id,omitempty"` // exact image ID the container runs
	Digests   []string `json:"digests,omitempty"`
	Tags      []string `json:"tags,omitempty"`
	Created   string   `json:"created,omitempty"`
	Version   string   `json:"version_label,omitempty"`
	Pinned    bool     `json:"pinned"` // running version is known exactly
	Build     *Build   `json:"build,omitempty"`
	SizeBytes int64    `json:"size_bytes,omitempty"`
}

type Build struct {
	Context    string `json:"context"`
	Dockerfile string `json:"dockerfile,omitempty"`
	GitBranch  string `json:"git_branch,omitempty"`
	GitCommit  string `json:"git_commit,omitempty"`
	Note       string `json:"note"`
}

type Mount struct {
	Type      string  `json:"type"` // bind | volume | tmpfs
	Source    string  `json:"source"`
	Target    string  `json:"target"`
	Volume    string  `json:"volume,omitempty"`
	ReadOnly  bool    `json:"read_only"`
	Exists    bool    `json:"exists"`
	SizeBytes int64   `json:"size_bytes"`
	SizeKnown bool    `json:"size_known"`
	Owners    []Owner `json:"owners,omitempty"`
	Sampled   bool    `json:"owners_sampled,omitempty"`
	Note      string  `json:"note,omitempty"`
}

// Owner is a numeric uid:gid found in a mount's data, with a file count.
type Owner struct {
	UID   uint32 `json:"uid"`
	GID   uint32 `json:"gid"`
	Count int    `json:"count"`
}

type Volume struct {
	ID         string   `json:"id"`
	Name       string   `json:"name"`
	Driver     string   `json:"driver"`
	Mountpoint string   `json:"mountpoint"`
	Project    string   `json:"project,omitempty"`
	Anonymous  bool     `json:"anonymous"`
	Status     string   `json:"status"` // in-use | stopped-container | declared-stopped-project | orphaned
	UsedBy     []string `json:"used_by"`
	Reason     string   `json:"reason"`
	SizeBytes  int64    `json:"size_bytes"`
	SizeKnown  bool     `json:"size_known"`
	Owners     []Owner  `json:"owners,omitempty"`
}

type ProjectNet struct {
	Name     string `json:"name"`
	Declared string `json:"declared_as"`
	External bool   `json:"external"`
	Exists   bool   `json:"exists_on_host"`
}

type Network struct {
	ID       string   `json:"id"`
	Name     string   `json:"name"`
	Driver   string   `json:"driver"`
	Project  string   `json:"project,omitempty"`
	External bool     `json:"external"` // not created by a compose project
	IPv6     bool     `json:"ipv6_enabled"`
	Subnets  []string `json:"subnets"`
	Internal bool     `json:"internal,omitempty"`
}

type UnmanagedContainer struct {
	ID             string            `json:"id"`
	Name           string            `json:"name"`
	Origin         string            `json:"origin"` // docker-run | portainer | portainer-server | swarm
	NeedsAttention bool              `json:"needs_manual_attention"`
	Reason         string            `json:"reason"`
	State          string            `json:"state"`
	Image          Image             `json:"image"`
	Container      ContainerRef      `json:"container"`
	Mounts         []Mount           `json:"mounts"`
	Networks       []string          `json:"networks"`
	Ports          []string          `json:"ports"`
	EnvKeys        []string          `json:"env_keys"`
	SecretKeys     []string          `json:"secret_keys"`
	Labels         map[string]string `json:"labels,omitempty"`
	Healthcheck    string            `json:"healthcheck,omitempty"`
	Command        string            `json:"command,omitempty"`
	Privileged     bool              `json:"privileged,omitempty"`
	NetworkMode    string            `json:"network_mode,omitempty"`
	VersionEnv     map[string]string `json:"version_env,omitempty"`
}

// ---- Databases / NPM --------------------------------------------------------

type Databases struct {
	Postgres []Postgres `json:"postgres"`
	SQLite   []SQLite   `json:"sqlite"`
}

type Postgres struct {
	ID            string   `json:"id"`
	Location      string   `json:"location"` // container | host
	Project       string   `json:"project,omitempty"`
	Service       string   `json:"service,omitempty"`
	Container     string   `json:"container,omitempty"`
	Image         string   `json:"image,omitempty"`
	Version       string   `json:"version,omitempty"`
	VersionSource string   `json:"version_source,omitempty"`
	Running       bool     `json:"running"`
	DataPath      string   `json:"data_path,omitempty"`
	Cluster       string   `json:"cluster,omitempty"`
	Port          int      `json:"port,omitempty"`
	SizeBytes     int64    `json:"size_bytes"`
	SizeKnown     bool     `json:"size_known"`
	Dependents    []string `json:"dependents,omitempty"`
	SecretKeys    []string `json:"secret_keys,omitempty"`
	Migration     string   `json:"migration"` // dump-restore
	Notes         []string `json:"notes,omitempty"`
}

type SQLite struct {
	ID         string        `json:"id"`
	Path       string        `json:"path"`
	SizeBytes  int64         `json:"size_bytes"`
	PageSize   int           `json:"page_size,omitempty"`
	WALMode    bool          `json:"wal_mode"`
	Related    []SQLiteExtra `json:"related_files"`
	Owner      *SQLiteOwner  `json:"owner,omitempty"`
	AppRunning bool          `json:"app_running"`
	Migration  string        `json:"migration"` // copy-after-stop
	Notes      []string      `json:"notes,omitempty"`
}

type SQLiteExtra struct {
	Path      string `json:"path"`
	Kind      string `json:"kind"` // wal | shm | journal
	SizeBytes int64  `json:"size_bytes"`
}

type SQLiteOwner struct {
	Project       string `json:"project,omitempty"`
	Service       string `json:"service,omitempty"`
	Container     string `json:"container,omitempty"`
	ContainerPath string `json:"container_path,omitempty"`
}

type NPMInstance struct {
	ID             string        `json:"id"`
	Project        string        `json:"project,omitempty"`
	Service        string        `json:"service,omitempty"`
	Container      string        `json:"container,omitempty"`
	Running        bool          `json:"running"`
	Image          Image         `json:"image"`
	Version        string        `json:"version,omitempty"`
	VersionSource  string        `json:"version_source,omitempty"`
	DataPath       string        `json:"data_path,omitempty"`
	LetsEncrypt    string        `json:"letsencrypt_path,omitempty"`
	DataSize       int64         `json:"data_size_bytes"`
	LESize         int64         `json:"letsencrypt_size_bytes"`
	SizesKnown     bool          `json:"sizes_known"`
	DBType         string        `json:"database_type"` // sqlite | mysql | unknown
	DBPath         string        `json:"database_path,omitempty"`
	DBRelated      []SQLiteExtra `json:"database_related_files,omitempty"`
	ProxyHostFiles int           `json:"proxy_host_config_files"`
	Certificates   int           `json:"certificates"`
	AdminPort      string        `json:"admin_port_published,omitempty"`
	Notes          []string      `json:"notes,omitempty"`
}

// ---- Jobs / scripts / backups ----------------------------------------------

type Job struct {
	ID           string      `json:"id"`
	Kind         string      `json:"kind"` // cron | systemd-timer
	Owner        string      `json:"owner,omitempty"`
	Schedule     string      `json:"schedule"`
	Enabled      bool        `json:"enabled"`
	Command      string      `json:"command"`
	Source       string      `json:"source"`
	Package      string      `json:"package,omitempty"`
	Scripts      []string    `json:"scripts"`
	Tools        []string    `json:"tools"`
	Containers   []string    `json:"containers,omitempty"`
	Missing      []string    `json:"missing_dependencies,omitempty"`
	EnvKeys      []string    `json:"env_keys,omitempty"`
	SecretRefs   []SecretRef `json:"secret_refs,omitempty"`
	Credentials  []CredFile  `json:"credential_files,omitempty"`
	Destinations []string    `json:"destinations,omitempty"`
	DatedOutput  bool        `json:"dated_output"`
}

type Script struct {
	Path         string      `json:"path"`
	SizeBytes    int64       `json:"size_bytes"`
	Readable     bool        `json:"readable"`
	Error        string      `json:"error,omitempty"`
	Tools        []string    `json:"tools"`
	HostTools    []string    `json:"-"` // tools run on the host, not inside docker exec
	Containers   []string    `json:"containers,omitempty"`
	Destinations []string    `json:"destinations,omitempty"`
	DatedOutput  bool        `json:"dated_output"`
	Sourced      []string    `json:"sourced,omitempty"`
	SecretRefs   []SecretRef `json:"secret_refs,omitempty"`
	Credentials  []CredFile  `json:"credential_files,omitempty"`
}

// SecretRef says where a secret is used, never what it is.
type SecretRef struct {
	Name   string `json:"name"`
	Where  string `json:"where"`  // path:line
	Inline bool   `json:"inline"` // value is written in the file itself
}

type CredFile struct {
	Path   string `json:"path"`
	Kind   string `json:"kind"`
	Exists bool   `json:"exists"`
	Mode   string `json:"mode,omitempty"`
}

type Backup struct {
	ID         string   `json:"id"`
	Kind       string   `json:"kind"` // job | script | container | repository | dump-folder | volume
	Name       string   `json:"name"`
	Path       string   `json:"path,omitempty"`
	Confidence string   `json:"confidence"` // high | medium | low
	Tools      []string `json:"tools,omitempty"`
	Reasons    []string `json:"reasons"`
	Related    []string `json:"related,omitempty"`
	Newest     string   `json:"newest_output,omitempty"`
	FileCount  int      `json:"output_files,omitempty"`
}

type Attention struct {
	Severity string `json:"severity"` // warn | info
	Area     string `json:"area"`
	Item     string `json:"item"`
	Message  string `json:"message"`
}
