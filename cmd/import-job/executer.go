package main

import (
	"context"
	"errors"
	"fmt"
	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/cloudogu/ces-importer/api/importer"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/cloudogu/ces-importer/migration"
	migrationConfig "github.com/cloudogu/ces-importer/migration/config"
	migrationFQDN "github.com/cloudogu/ces-importer/migration/fqdn"
	"github.com/cloudogu/ces-importer/migration/sync"
	"github.com/cloudogu/k8s-registry-lib/repository"
	"log/slog"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

type dataSyncer interface {
	SyncData(ctx context.Context) error
	SyncPlan(context.Context, migration.Plan, sync.SelectEndpoint) error
}

type configSyncer interface {
	SyncConfig(ctx context.Context) error
}

type fqdnChanger interface {
	ChangeFQDN(ctx context.Context) error
}

type ImportExecuter struct {
	plan      *migration.Plan
	target    client.Client
	namespace string
	api       *exporter.Service
	configSyncer
	dataSyncer
	fqdnChanger
}

func NewImportExecuter(cfg configuration.Job, apiService *exporter.Service, k8sClientSet importer.K8sClients) *ImportExecuter {
	globalConfigRepo := repository.NewGlobalConfigRepository(k8sClientSet.ConfigMap)
	doguConfigRepo := repository.NewDoguConfigRepository(k8sClientSet.ConfigMap)
	sensitiveDoguConfigRepo := repository.NewSensitiveDoguConfigRepository(k8sClientSet.Secret)

	configRepos := migrationConfig.NewConfigRepos(globalConfigRepo, doguConfigRepo, sensitiveDoguConfigRepo)

	ds := sync.NewRsyncSyncer(cfg.ExporterHost, cfg.User, cfg.PrivateSSHKeyPath, apiService.ExportDoguService, apiService.SystemInfoService, cfg.Exclude, cfg.DoguVolumeBasePath, cfg.ExcludedDogus, cfg.ChecksumDogus, cfg.Verbose)
	cs := migrationConfig.NewConfigImporter(cfg.DoguVolumeBasePath, apiService.ConfigService, *configRepos, k8sClientSet.BackupSchedule, cfg.AdditionalExcludedGlobalConfigurationKeys, cfg.ExcludedDoguConfigurations)
	fc := migrationFQDN.NewService(apiService.ConfigService, globalConfigRepo, k8sClientSet.ConfigMap, k8sClientSet.Secret)

	return &ImportExecuter{
		configSyncer: cs,
		namespace:    cfg.General.Namespace,
		api:          apiService,
		dataSyncer:   ds,
		fqdnChanger:  fc,
	}
}

func (j ImportExecuter) Start(ctx context.Context) error {
	slog.Info("Starting data and configuration sync.")
	var syncError error

	if j.plan != nil {
		if err := j.dataSyncer.SyncPlan(ctx, *j.plan, j.api.Select); err != nil {
			return err
		}
		for _, owner := range j.plan.Owners {
			if owner.Category == discovery.DoguV2 {
				continue
			}
			config, err := j.api.OwnerConfig(ctx, owner)
			if err == nil {
				err = migrationConfig.ApplyOwner(ctx, j.target, j.namespace, owner, config)
			}
			if err != nil {
				return fmt.Errorf("configuration for %s %s: %w", owner.Type, owner.Name, err)
			}
		}
	} else if err := j.dataSyncer.SyncData(ctx); err != nil {
		syncError = errors.Join(syncError, err)
	} else {
		slog.Info("Dogu data has been synced successfully.")
	}

	if err := j.configSyncer.SyncConfig(ctx); err != nil {
		syncError = errors.Join(syncError, err)
	} else {
		slog.Info("Configuration has been synced successfully.")
	}

	if syncError != nil {
		return syncError
	}

	if !migration.TriggerFQDNChange(ctx) {
		slog.Info("No FQDN change triggered.")
		return nil
	}

	if err := j.ChangeFQDN(ctx); err != nil {
		return fmt.Errorf("failed to change fqdn: %w", err)
	}

	slog.Info("FQDN has been changed.")

	return nil
}
