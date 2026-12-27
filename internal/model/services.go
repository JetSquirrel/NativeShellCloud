package model

// Service is one thing an app gets from cloud.ts without naming the cloud
// product behind it: it declares a collection, and D1, DynamoDB or
// PostgreSQL holds the records. Which product that is belongs to the kind of
// target (CapSet.Native).
type Service struct {
	Name     string   `json:"name"`
	Declared string   `json:"declared"` // how cloud.ts asks for it
	What     string   `json:"what"`
	Caps     []string `json:"-"` // the capabilities it is made of
	// Options are ways of declaring it that not every kind can run.
	Options []Option `json:"-"`
}

// Option is a declaration that needs a capability of its own.
type Option struct {
	Cap, Declared string
}

// Services is every service, in the order they are shown.
var Services = []Service{
	{Name: "auth", Declared: "auth.emailOTP()", What: "Members sign in with a code mailed to them",
		Caps:    []string{CapEmailOTP, CapSignup},
		Options: []Option{{CapSignup, "auth.emailOTP({ signup: 'open' })"}}},
	{Name: "collection", Declared: "collection({ ... }).owner()", What: "Records that only their owner reads and writes",
		Caps:    []string{CapOwnerApp, CapOwnerRLS, CapString, CapBoolean},
		Options: []Option{{CapOwnerRLS, ".owner({ enforce: 'database' })"}}},
	{Name: "storage", Declared: "storage({ maxSize: '20MB' }).owner()", What: "Files that only their owner reads and writes",
		Caps: []string{CapStorage}},
	{Name: "site", Declared: "site.static('dir')", What: "The app's web files, at the same address as the API",
		Caps: []string{CapSite}},
	{Name: "api", Declared: "generated", What: "The HTTP API in front of the others, the same on every cloud"},
}
