package gateway

import "os"

// Config is the gateway's environment. DATABASE_URL may be empty: pgx then
// assembles the connection from the PG* variables (PGHOST, PGPORT, ...).
type Config struct {
	Audience         string
	LiteLLMURL       string
	LiteLLMMasterKey string
	DatabaseURL      string
	Port             string
	// the tool connectors' keys (secret factory/gateway-tool-keys) and
	// factoryd's internal endpoint with its bearer (factory/gateway-factoryd)
	FirecrawlKey  string
	ReplicateKey  string
	FalKey        string
	LabelKey      string // TypeSafe AI's, the label model's
	FactorydURL   string
	FactorydToken string
	// the commissioning connector: the agent Hetzner project's token
	// (secret factory/hetzner-agent), the cluster nodes' IPv4s (the SSH
	// sources, ConfigMap cluster-facts) and OpenBao, the SSH CA
	HetznerAgentKey string
	AgentSSHSources string
	OpenBaoURL      string
}

func ConfigFromEnv() Config {
	return Config{
		Audience:         getEnv("GATEWAY_AUDIENCE", defaultAudience),
		LiteLLMURL:       os.Getenv("LITELLM_URL"),
		LiteLLMMasterKey: os.Getenv("LITELLM_MASTER_KEY"),
		DatabaseURL:      os.Getenv("DATABASE_URL"),
		Port:             getEnv("PORT", "8081"),
		FirecrawlKey:     os.Getenv("FIRECRAWL_KEY"),
		ReplicateKey:     os.Getenv("REPLICATE_KEY"),
		FalKey:           os.Getenv("FAL_AI_KEY"),
		LabelKey:         os.Getenv("TYPESAFE_AI_KEY"),
		FactorydURL:      getEnv("FACTORYD_URL", "http://factoryd.factory.svc.cluster.local:8080"),
		FactorydToken:    os.Getenv("FACTORYD_TOKEN"),
		HetznerAgentKey:  os.Getenv("HETZNER_AGENT_KEY"),
		AgentSSHSources:  os.Getenv("AGENT_SSH_SOURCES"),
		OpenBaoURL:       getEnv("OPENBAO_URL", "http://openbao.platform.svc.cluster.local:8200"),
	}
}

func getEnv(key, fallback string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return fallback
}
