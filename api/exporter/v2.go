package exporter

import (
	"context"
	"encoding/json"
	"fmt"
	"path"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/migration"
	config "github.com/cloudogu/ces-importer/migration/config"
)

const pathV2ExportMode = "/v2/export/mode"

func (s *ExportModeService) ValidateActive(ctx context.Context) error {
	ctx, cancel := context.WithTimeout(ctx, 30*time.Second)
	defer cancel()
	data, err := s.apiClient.DoGetRequest(ctx, pathV2ExportMode)
	if err != nil {
		return err
	}
	var status struct{ State, Reason string }
	if err = json.Unmarshal(data, &status); err != nil {
		return err
	}
	if status.State != "active" {
		return fmt.Errorf("export mode %q: %s", status.State, status.Reason)
	}
	return nil
}

func (s *ExportDoguService) Exports(ctx context.Context, owner discovery.Owner) ([]migration.Export, error) {
	data, err := s.apiClient.DoGetRequest(ctx, path.Join("/v2/export", string(owner.Type), owner.Name))
	if err != nil {
		return nil, err
	}
	var result []migration.Export
	if err = json.Unmarshal(data, &result); err != nil {
		return nil, err
	}
	if result == nil {
		return nil, fmt.Errorf("expected PVC inventory array")
	}
	for _, entry := range result {
		if err := entry.Validate(owner); err != nil {
			return nil, err
		}
	}
	return result, nil
}

func (s *ExportDoguService) Select(ctx context.Context, entry migration.Export) (int, error) {
	data, err := s.apiClient.DoPostRequest(ctx, path.Join("/v2/export", string(entry.OwnerType), entry.OwnerName, entry.EndpointID), nil)
	if err != nil {
		return 0, err
	}
	var selected struct {
		OwnerType             discovery.OwnerType
		OwnerName, EndpointID string
		ExporterPort          int
		PVCs                  []struct{ PVCName, SourcePath string }
	}
	if err = json.Unmarshal(data, &selected); err != nil {
		return 0, err
	}
	if selected.OwnerType != entry.OwnerType || selected.OwnerName != entry.OwnerName || selected.EndpointID != entry.EndpointID || selected.ExporterPort < 1 || selected.ExporterPort > 65535 {
		return 0, fmt.Errorf("unexpected endpoint selection")
	}
	matches := 0
	for _, pvc := range selected.PVCs {
		if pvc.PVCName == entry.PVCName {
			if pvc.SourcePath != entry.SourcePath {
				return 0, fmt.Errorf("source path changed")
			}
			matches++
		}
	}
	if matches != 1 {
		return 0, fmt.Errorf("selected endpoint has %d matching PVCs", matches)
	}
	return selected.ExporterPort, nil
}

func (s *ConfigService) OwnerConfig(ctx context.Context, owner discovery.Owner) (config.OwnerConfiguration, error) {
	var result config.OwnerConfiguration
	data, err := s.apiClient.DoGetRequest(ctx, path.Join("/v2/configuration", string(owner.Type), owner.Name))
	if err != nil {
		return result, err
	}
	if err = json.Unmarshal(data, &result); err != nil {
		return result, fmt.Errorf("invalid owner configuration response")
	}
	return result, nil
}
