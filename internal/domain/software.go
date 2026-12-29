package domain

import (
	"fmt"
	"strings"
)

// Software identifies a product release shared by any number of hosts and services.
type Software struct {
	ID      int64  `yaml:"id" json:"id"`
	Name    string `yaml:"name" json:"name"`
	Version string `yaml:"version" json:"version"`
	Subtype string `yaml:"subtype" json:"subtype"`
	Notes   string `yaml:"notes" json:"notes"`
}

// Validate allows custom subtypes and releases with unknown versions.
func (s Software) Validate() error {
	if strings.TrimSpace(s.Name) == "" {
		return fmt.Errorf("name is required")
	}
	return nil
}

// Label distinguishes releases in relationship selectors and activity.
func (s Software) Label() string {
	if s.Version == "" {
		return s.Name
	}
	return s.Name + " " + s.Version
}
