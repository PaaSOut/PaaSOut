// Package digitalocean reads DigitalOcean App Platform apps: from an app spec file
// (.do/app.yaml) and from the App Platform API (do:<app>; the same structure, as JSON).
package digitalocean

// The structs mirror the App Platform spec (https://docs.digitalocean.com/products/app-platform/reference/app-spec/).
// Each carries yaml and json tags so one parser reads both a spec file and the API's JSON.

type Spec struct {
	Name                         string         `yaml:"name" json:"name"`
	Region                       string         `yaml:"region" json:"region"`
	Envs                         []EnvVar       `yaml:"envs" json:"envs"`
	Services                     []Component    `yaml:"services" json:"services"`
	Workers                      []Component    `yaml:"workers" json:"workers"`
	Jobs                         []Component    `yaml:"jobs" json:"jobs"`
	StaticSites                  []Component    `yaml:"static_sites" json:"static_sites"`
	Functions                    []any          `yaml:"functions" json:"functions"`
	Databases                    []Database     `yaml:"databases" json:"databases"`
	Domains                      []Domain       `yaml:"domains" json:"domains"`
	Ingress                      *Ingress       `yaml:"ingress" json:"ingress"`
	Alerts                       []any          `yaml:"alerts" json:"alerts"`
	Features                     []string       `yaml:"features" json:"features"`
	VPC                          *VPC           `yaml:"vpc" json:"vpc"`
	Egress                       map[string]any `yaml:"egress" json:"egress"`
	Maintenance                  map[string]any `yaml:"maintenance" json:"maintenance"`
	DisableEdgeCache             bool           `yaml:"disable_edge_cache" json:"disable_edge_cache"`
	DisableEmailObfuscation      bool           `yaml:"disable_email_obfuscation" json:"disable_email_obfuscation"`
	EnhancedThreatControlEnabled bool           `yaml:"enhanced_threat_control_enabled" json:"enhanced_threat_control_enabled"`
}

type Component struct {
	Name                string         `yaml:"name" json:"name"`
	GitHub              *GitRepo       `yaml:"github" json:"github"`
	GitLab              *GitRepo       `yaml:"gitlab" json:"gitlab"`
	Bitbucket           *GitRepo       `yaml:"bitbucket" json:"bitbucket"`
	Git                 *PlainGit      `yaml:"git" json:"git"`
	Image               *Image         `yaml:"image" json:"image"`
	DockerfilePath      string         `yaml:"dockerfile_path" json:"dockerfile_path"`
	SourceDir           string         `yaml:"source_dir" json:"source_dir"`
	BuildCommand        string         `yaml:"build_command" json:"build_command"`
	RunCommand          string         `yaml:"run_command" json:"run_command"`
	EnvironmentSlug     string         `yaml:"environment_slug" json:"environment_slug"`
	Envs                []EnvVar       `yaml:"envs" json:"envs"`
	InstanceSizeSlug    string         `yaml:"instance_size_slug" json:"instance_size_slug"`
	InstanceCount       int            `yaml:"instance_count" json:"instance_count"`
	Autoscaling         *Autoscaling   `yaml:"autoscaling" json:"autoscaling"`
	HTTPPort            int            `yaml:"http_port" json:"http_port"`
	InternalPorts       []int          `yaml:"internal_ports" json:"internal_ports"`
	HealthCheck         *HealthCheck   `yaml:"health_check" json:"health_check"`
	LivenessHealthCheck *HealthCheck   `yaml:"liveness_health_check" json:"liveness_health_check"`
	Routes              []Route        `yaml:"routes" json:"routes"`
	CORS                map[string]any `yaml:"cors" json:"cors"`
	LogDestinations     []any          `yaml:"log_destinations" json:"log_destinations"`
	Alerts              []any          `yaml:"alerts" json:"alerts"`
	Termination         map[string]any `yaml:"termination" json:"termination"`
	// Jobs.
	Kind     string    `yaml:"kind" json:"kind"`
	Schedule *Schedule `yaml:"schedule" json:"schedule"`
	// Static sites.
	OutputDir        string `yaml:"output_dir" json:"output_dir"`
	IndexDocument    string `yaml:"index_document" json:"index_document"`
	ErrorDocument    string `yaml:"error_document" json:"error_document"`
	CatchallDocument string `yaml:"catchall_document" json:"catchall_document"`
}

type GitRepo struct {
	Repo         string `yaml:"repo" json:"repo"`
	Branch       string `yaml:"branch" json:"branch"`
	DeployOnPush bool   `yaml:"deploy_on_push" json:"deploy_on_push"`
}

type PlainGit struct {
	RepoCloneURL string `yaml:"repo_clone_url" json:"repo_clone_url"`
	Branch       string `yaml:"branch" json:"branch"`
}

type Image struct {
	RegistryType        string         `yaml:"registry_type" json:"registry_type"`
	Registry            string         `yaml:"registry" json:"registry"`
	Repository          string         `yaml:"repository" json:"repository"`
	Tag                 string         `yaml:"tag" json:"tag"`
	Digest              string         `yaml:"digest" json:"digest"`
	DeployOnPush        map[string]any `yaml:"deploy_on_push" json:"deploy_on_push"`
	RegistryCredentials string         `yaml:"registry_credentials" json:"registry_credentials"`
}

type EnvVar struct {
	Key   string `yaml:"key" json:"key"`
	Value string `yaml:"value" json:"value"`
	Scope string `yaml:"scope" json:"scope"` // RUN_TIME, BUILD_TIME, RUN_AND_BUILD_TIME
	Type  string `yaml:"type" json:"type"`   // GENERAL, SECRET
}

type Autoscaling struct {
	MinInstanceCount int            `yaml:"min_instance_count" json:"min_instance_count"`
	MaxInstanceCount int            `yaml:"max_instance_count" json:"max_instance_count"`
	Metrics          map[string]any `yaml:"metrics" json:"metrics"`
}

type HealthCheck struct {
	HTTPPath            string `yaml:"http_path" json:"http_path"`
	Port                int    `yaml:"port" json:"port"`
	InitialDelaySeconds int    `yaml:"initial_delay_seconds" json:"initial_delay_seconds"`
	PeriodSeconds       int    `yaml:"period_seconds" json:"period_seconds"`
	TimeoutSeconds      int    `yaml:"timeout_seconds" json:"timeout_seconds"`
	SuccessThreshold    int    `yaml:"success_threshold" json:"success_threshold"`
	FailureThreshold    int    `yaml:"failure_threshold" json:"failure_threshold"`
}

type Route struct {
	Path               string `yaml:"path" json:"path"`
	PreservePathPrefix bool   `yaml:"preserve_path_prefix" json:"preserve_path_prefix"`
}

type Schedule struct {
	Cron     string `yaml:"cron" json:"cron"`
	TimeZone string `yaml:"time_zone" json:"time_zone"`
}

type Database struct {
	Name        string `yaml:"name" json:"name"`
	Engine      string `yaml:"engine" json:"engine"` // PG, MYSQL, REDIS, VALKEY, MONGODB, KAFKA, OPENSEARCH
	Version     string `yaml:"version" json:"version"`
	Production  bool   `yaml:"production" json:"production"`
	ClusterName string `yaml:"cluster_name" json:"cluster_name"`
	DBName      string `yaml:"db_name" json:"db_name"`
	DBUser      string `yaml:"db_user" json:"db_user"`
	Size        string `yaml:"size" json:"size"`
	NumNodes    int    `yaml:"num_nodes" json:"num_nodes"`
}

type Domain struct {
	Domain            string `yaml:"domain" json:"domain"`
	Type              string `yaml:"type" json:"type"` // DEFAULT, PRIMARY, ALIAS
	Wildcard          bool   `yaml:"wildcard" json:"wildcard"`
	Zone              string `yaml:"zone" json:"zone"`
	MinimumTLSVersion string `yaml:"minimum_tls_version" json:"minimum_tls_version"`
}

type Ingress struct {
	Rules []IngressRule `yaml:"rules" json:"rules"`
}

type IngressRule struct {
	Match     *IngressMatch  `yaml:"match" json:"match"`
	Component *IngressTarget `yaml:"component" json:"component"`
	Redirect  map[string]any `yaml:"redirect" json:"redirect"`
	CORS      map[string]any `yaml:"cors" json:"cors"`
}

type IngressMatch struct {
	Path *struct {
		Prefix string `yaml:"prefix" json:"prefix"`
	} `yaml:"path" json:"path"`
	Authority *struct {
		Exact string `yaml:"exact" json:"exact"`
	} `yaml:"authority" json:"authority"`
}

type IngressTarget struct {
	Name               string `yaml:"name" json:"name"`
	PreservePathPrefix bool   `yaml:"preserve_path_prefix" json:"preserve_path_prefix"`
	Rewrite            string `yaml:"rewrite" json:"rewrite"`
}

type VPC struct {
	ID string `yaml:"id" json:"id"`
}
