package exporter

import (
	"context"
	"encoding/json"
	"fmt"
	"path"

	"github.com/cloudogu/ces-exporter/discovery"
	"k8s.io/apimachinery/pkg/util/validation"
)

// SelectSSHPort selects an export endpoint for the owner and returns its SSH port.
func (s *ExportDoguService) SelectSSHPort(ctx context.Context, owner discovery.Owner) (int, error) {
	ownerPath := path.Join("/v2/export", string(owner.Type), owner.Name)
	data, err := s.apiClient.DoGetRequest(ctx, ownerPath)
	if err != nil {
		return 0, err
	}
	var entries []struct {
		OwnerType             discovery.OwnerType
		OwnerName, EndpointID string
	}
	if err := json.Unmarshal(data, &entries); err != nil {
		return 0, fmt.Errorf("decode export endpoints: %w", err)
	}
	if len(entries) == 0 {
		return 0, fmt.Errorf("no SSH endpoint")
	}
	entry := entries[0]
	if entry.OwnerType != owner.Type || entry.OwnerName != owner.Name || entry.EndpointID == "" || len(validation.IsValidLabelValue(entry.EndpointID)) > 0 {
		return 0, fmt.Errorf("unexpected SSH endpoint")
	}

	data, err = s.apiClient.DoPostRequest(ctx, path.Join(ownerPath, entry.EndpointID), nil)
	if err != nil {
		return 0, err
	}
	var selected struct {
		OwnerType             discovery.OwnerType
		OwnerName, EndpointID string
		ExporterPort          int
	}
	if err := json.Unmarshal(data, &selected); err != nil {
		return 0, fmt.Errorf("decode selected SSH endpoint: %w", err)
	}
	if selected.OwnerType != owner.Type || selected.OwnerName != owner.Name || selected.EndpointID != entry.EndpointID || selected.ExporterPort < 1 || selected.ExporterPort > 65535 {
		return 0, fmt.Errorf("unexpected SSH endpoint selection")
	}
	return selected.ExporterPort, nil
}
