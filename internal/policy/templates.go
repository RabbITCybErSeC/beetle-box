package policy

// OfflineProfile returns the strictest built-in profile with zero outbound allow rules.
func OfflineProfile() Profile {
	return Profile{
		Name:            "offline",
		RateLimitPerMin: 0,
	}
}

// AgentOnlyProfile returns a least-privilege profile allowing only model API HTTPS endpoints.
func AgentOnlyProfile() Profile {
	return Profile{
		Name:            "agent-only",
		RateLimitPerMin: 60,
		Rules: []Rule{
			{ID: "allow-anthropic", Action: ActionAllow, Host: "api.anthropic.com", Port: 443, Comment: "Anthropic API"},
			{ID: "allow-openai", Action: ActionAllow, Host: "api.openai.com", Port: 443, Comment: "OpenAI API"},
			{ID: "allow-gemini", Action: ActionAllow, Host: "generativelanguage.googleapis.com", Port: 443, Comment: "Google Gemini API"},
			{ID: "allow-copilot", Action: ActionAllow, Host: "api.githubcopilot.com", Port: 443, Comment: "GitHub Copilot API"},
		},
	}
}

// ProjectDevProfile returns a development profile allowing model APIs and common package registries over HTTPS.
func ProjectDevProfile() Profile {
	rules := append([]Rule{}, AgentOnlyProfile().Rules...)
	rules = append(rules,
		Rule{ID: "allow-npm", Action: ActionAllow, Host: "registry.npmjs.org", Port: 443, Comment: "npm registry"},
		Rule{ID: "allow-pypi", Action: ActionAllow, Host: "pypi.org", Port: 443, Comment: "PyPI index"},
		Rule{ID: "allow-pypi-files", Action: ActionAllow, Host: "files.pythonhosted.org", Port: 443, Comment: "PyPI package files"},
		Rule{ID: "allow-goproxy", Action: ActionAllow, Host: "proxy.golang.org", Port: 443, Comment: "Go module proxy"},
		Rule{ID: "allow-gosum", Action: ActionAllow, Host: "sum.golang.org", Port: 443, Comment: "Go checksum database"},
		Rule{ID: "allow-crates", Action: ActionAllow, Host: "crates.io", Port: 443, Comment: "Rust crates index"},
		Rule{ID: "allow-crates-cdn", Action: ActionAllow, Host: "static.crates.io", Port: 443, Comment: "Rust crates CDN"},
		Rule{ID: "allow-github", Action: ActionAllow, Host: "github.com", Port: 443, Comment: "GitHub HTTPS"},
		Rule{ID: "allow-github-api", Action: ActionAllow, Host: "api.github.com", Port: 443, Comment: "GitHub REST/GraphQL API"},
	)

	return Profile{
		Name:            "project-dev",
		RateLimitPerMin: 120,
		Rules:           rules,
	}
}

// BuiltinTemplates returns all built-in policy profile templates in least-to-most permissive order.
func BuiltinTemplates() []Profile {
	return []Profile{
		OfflineProfile(),
		AgentOnlyProfile(),
		ProjectDevProfile(),
	}
}
