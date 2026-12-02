package main

import (
	"errors"
	"fmt"
	"net"
	"net/url"
	"strings"

	"github.com/ancyloce/contelys-cloud-organization-access/internal/infrastructure/postgres"
)

// settings are the values of the configuration file that Ansible renders for one instance. None
// of them changes while the instance runs: a changed file is refused, and the values in force
// stay until the next start.
type settings struct {
	Listen string `yaml:"listen"`
	TLS    struct {
		Certificate string `yaml:"certificate"`
		Key         string `yaml:"key"`
		Authority   string `yaml:"authority"`
	} `yaml:"tls"`
	Database struct {
		URL          string `yaml:"url"`
		PasswordFile string `yaml:"password_file"`
	} `yaml:"database"`
	Kafka struct {
		Brokers []string `yaml:"brokers"`
	} `yaml:"kafka"`
	Internal struct {
		// URL is Edge's internal listener, through which Organization Access makes every call.
		URL string `yaml:"url"`
	} `yaml:"internal"`
	Telemetry struct {
		CollectorURL string `yaml:"collector_url"`
	} `yaml:"telemetry"`
}

// validate refuses values with which Organization Access cannot run. Its errors name the setting
// and never repeat a value, which may hold a credential.
func validate(s settings) error {
	for _, setting := range []struct{ name, value string }{
		{"listen", s.Listen}, {"tls.certificate", s.TLS.Certificate}, {"tls.key", s.TLS.Key},
		{"tls.authority", s.TLS.Authority}, {"database.url", s.Database.URL},
		{"database.password_file", s.Database.PasswordFile}, {"internal.url", s.Internal.URL},
	} {
		if strings.TrimSpace(setting.value) == "" {
			return fmt.Errorf("%s is required", setting.name)
		}
	}
	if _, _, err := net.SplitHostPort(s.Listen); err != nil {
		return errors.New("listen is not a host and port")
	}
	if err := postgres.CheckURL(s.Database.URL); err != nil {
		return err
	}
	if len(s.Kafka.Brokers) == 0 {
		return errors.New("kafka.brokers is required")
	}
	if !isHTTPS(s.Internal.URL) {
		return errors.New("internal.url must be an https URL")
	}
	if s.Telemetry.CollectorURL != "" && !isHTTPS(s.Telemetry.CollectorURL) {
		return errors.New("telemetry.collector_url must be an https URL")
	}
	return nil
}

func isHTTPS(raw string) bool {
	u, err := url.Parse(raw)
	return err == nil && u.Scheme == "https" && u.Host != ""
}
