package exporter

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/cloudogu/ces-importer/configuration"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/require"
)

func TestNewSystemInfoClient(t *testing.T) {
	tests := []struct {
		name          string
		apiClient     *Client
		expectedError bool
	}{
		{
			name:          "Valid inputs",
			apiClient:     &Client{},
			expectedError: false,
		},
		{
			name:          "Nil apiClient",
			apiClient:     nil,
			expectedError: false,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			client := NewSystemInfoService(tt.apiClient)

			if client == nil {
				t.Fatalf("Expected non-nil SystemInfoService, got nil")
			}

			if client.apiClient != tt.apiClient {
				t.Errorf("Expected apiClient: %+v, got: %+v", tt.apiClient, client.apiClient)
			}
		})
	}
}

func TestSystemInfoClient_GetResources(t *testing.T) {
	t.Run("reads replica settings from the resource endpoint", func(t *testing.T) {
		api := newMockApiClient(t)
		api.EXPECT().DoGetRequest(testCtx, "/v2/resources").Return([]byte(`[
			{"ownerType":"dogu","ownerName":"modern","category":"doguv3","version":"1.0.0",
			 "pvcs":[{"pvcName":"data","capacityBytes":21474836480}],
			 "workloads":[{"kind":"Deployment","name":"modern","desiredReplicas":0}]}
		]`), nil)

		resources, err := NewSystemInfoService(api).GetResources(testCtx)

		require.NoError(t, err)
		require.Len(t, resources, 1)
		require.Len(t, resources[0].PVCs, 1)
		require.Equal(t, int64(20<<30), resources[0].PVCs[0].CapacityBytes)
		require.NotNil(t, resources[0].Workloads)
		require.Len(t, *resources[0].Workloads, 1)
		replicas := (*resources[0].Workloads)[0].DesiredReplicas
		require.NotNil(t, replicas)
		assert.Zero(t, *replicas)
	})

	t.Run("propagates a failed inventory request", func(t *testing.T) {
		api := newMockApiClient(t)
		api.EXPECT().DoGetRequest(testCtx, "/v2/resources").Return(nil, assert.AnError)

		_, err := NewSystemInfoService(api).GetResources(testCtx)

		require.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "GET /v2/resources")
	})

	t.Run("rejects a malformed workload replica count", func(t *testing.T) {
		api := newMockApiClient(t)
		api.EXPECT().DoGetRequest(testCtx, "/v2/resources").Return([]byte(`[
			{"ownerType":"dogu","ownerName":"modern","category":"doguv3",
			 "workloads":[{"kind":"Deployment","name":"modern","desiredReplicas":"two"}]}
		]`), nil)

		resources, err := NewSystemInfoService(api).GetResources(testCtx)

		require.ErrorContains(t, err, "decode /v2/resources")
		require.ErrorContains(t, err, "desiredReplicas")
		require.Nil(t, resources)
	})
}

func TestSystemInfoClient_GetSystemInfo(t *testing.T) {
	exampleJson := `{
	  "fqdn": "exporter.example.com",
	  "isMultinode": true,
	  "dogus": [
		{
		  "name": "official/redmine",
		  "version": "5.1.2-1",
		  "volume": {
			"sizeInBytes": 10737418240
		  }
		},
		{
		  "name": "official/jenkins",
		  "version": "2.414.3-2",
		  "volume": {
			"sizeInBytes": 21474836480
		  }
		}
	  ],
	  "components": [
		{
		  "name": "nginx",
		  "version": "1.24.0"
		},
		{
		  "name": "postgresql",
		  "version": "15.3"
		}
	  ]
	}`

	t.Run("should get system info successfully", func(t *testing.T) {
		mApiClient := newMockApiClient(t)
		mApiClient.EXPECT().DoGetRequest(testCtx, "/system-info").Return([]byte(exampleJson), nil)

		emc := &SystemInfoService{
			apiClient: mApiClient,
		}

		sysInfo, err := emc.GetSystemInfo(testCtx)

		require.NoError(t, err)
		assert.Equal(t, "exporter.example.com", sysInfo.FQDN)
		assert.True(t, sysInfo.IsMultinode)
		assert.Len(t, sysInfo.Dogus, 2)
		assert.Equal(t, "official/redmine", sysInfo.Dogus[0].Name)
		assert.Equal(t, "5.1.2-1", sysInfo.Dogus[0].Version)
		assert.Equal(t, int64(10737418240), sysInfo.Dogus[0].Volume.SizeInBytes)
		assert.Equal(t, "official/jenkins", sysInfo.Dogus[1].Name)
		assert.Equal(t, "2.414.3-2", sysInfo.Dogus[1].Version)
		assert.Equal(t, int64(21474836480), sysInfo.Dogus[1].Volume.SizeInBytes)
		assert.Len(t, sysInfo.Components, 2)
		assert.Equal(t, "nginx", sysInfo.Components[0].Name)
		assert.Equal(t, "1.24.0", sysInfo.Components[0].Version)
		assert.Equal(t, "postgresql", sysInfo.Components[1].Name)
		assert.Equal(t, "15.3", sysInfo.Components[1].Version)
	})

	t.Run("should fail get system info for error in request", func(t *testing.T) {
		mApiClient := newMockApiClient(t)
		mApiClient.EXPECT().DoGetRequest(testCtx, "/system-info").Return(nil, assert.AnError)

		emc := &SystemInfoService{
			apiClient: mApiClient,
		}

		_, err := emc.GetSystemInfo(testCtx)

		require.Error(t, err)
		assert.ErrorIs(t, err, assert.AnError)
		assert.ErrorContains(t, err, "failed to get system info:")
	})

	t.Run("should fail get system info for error while parsing response", func(t *testing.T) {
		mApiClient := newMockApiClient(t)
		mApiClient.EXPECT().DoGetRequest(testCtx, "/system-info").Return([]byte(`this is no json`), nil)

		emc := &SystemInfoService{
			apiClient: mApiClient,
		}

		_, err := emc.GetSystemInfo(testCtx)

		require.Error(t, err)
		assert.ErrorContains(t, err, "failed to parse system info response:")
	})
}

func TestPVCInventoryRequests(t *testing.T) {
	excluded := []string{"official/backup", "monitoring"}
	server := httptest.NewTLSServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		assert.Equal(t, excluded, r.URL.Query()["excludeDogu"])
		switch r.URL.Path {
		case exporterBasePath + pathResources:
			w.WriteHeader(http.StatusConflict)
			_, _ = w.Write([]byte(`{"message":"ambiguous PVC data-nexus-0"}`))
		case exporterBasePath + pathExportMode:
			_, _ = w.Write([]byte(`{"isActive":false,"reason":"missing PVC data-nexus-0"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(server.Close)
	service := NewServiceFromConfig(configuration.API{
		ExporterHost:   strings.TrimPrefix(server.URL, "https://"),
		ExporterApiKey: "key",
		SkipTLSVerify:  true,
	}, excluded...)
	_, err := service.GetResources(t.Context())
	require.ErrorContains(t, err, "ambiguous PVC data-nexus-0")
	_, err = service.GetExportMode(t.Context())
	require.ErrorContains(t, err, "missing PVC data-nexus-0")
}
