package main

import (
	"context"
	"encoding/json"
	"fmt"
	"github.com/cloudogu/ces-importer/api/exporter"
	"github.com/cloudogu/ces-importer/api/importer"
	"github.com/cloudogu/ces-importer/configuration"
	"github.com/cloudogu/ces-importer/logging"
	"github.com/cloudogu/ces-importer/migration"
	doguv3 "github.com/cloudogu/k8s-dogu-lib/v3/api/v3beta1"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/client-go/rest"
	"log/slog"
	"os"
	ctrl "sigs.k8s.io/controller-runtime"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

func main() {
	os.Exit(run())
}

func run() int {
	slog.Info("New import job started.")

	ctx := context.Background()
	ctx = migration.SetTriggerFQDNChangeFromEnv(ctx)

	jobConfig, err := configuration.ReadJobConfig()
	if err != nil {
		slog.Error("failed to read job configuration", "cause", err)
		return 1
	}

	slog.Debug("Successfully read job configuration")

	if lErr := logging.InitStructuredLogger(
		logging.WithLevel(jobConfig.Logging.Level),
		logging.WithComponent("import-job"),
	); lErr != nil {
		slog.Error("failed to initialize logger", "cause", lErr)
		return 1
	}

	slog.Debug("Successfully initialized logger")

	exportAPIService := exporter.NewServiceFromConfig(
		jobConfig.API,
	)
	slog.Debug("Successfully created service for exporter API")

	k8sRestConfig, err := ctrl.GetConfig()
	if err != nil {
		slog.Error("failed to read kube config", "cause", err)
		return 1
	}

	k8sClientSet, err := importer.CreateK8SClientSet(k8sRestConfig, jobConfig.General.Namespace)
	if err != nil {
		slog.Error("failed to create k8s client set", "cause", err)
		return 1
	}

	slog.Debug("Successfully created k8s client set")

	importJob := NewImportExecuter(jobConfig, exportAPIService, k8sClientSet)

	if raw, ok := os.LookupEnv(migration.PlanEnv); ok {
		if err := configurePlan(importJob, raw, k8sRestConfig); err != nil {
			slog.Error("Configure migration plan", "error", err)
			return 1
		}
	}
	slog.Info("Import executer created, start data synchronization...")

	err = importJob.Start(ctx)
	if err != nil {
		slog.Error("Import job failed", "cause", err)
		return 1
	}

	slog.Info("Import job finished.")
	return 0
}

func configurePlan(job *ImportExecuter, raw string, config *rest.Config) error {
	var plan migration.Plan
	if err := json.Unmarshal([]byte(raw), &plan); err != nil {
		return fmt.Errorf("invalid migration plan: %w", err)
	}
	scheme := runtime.NewScheme()
	builder := runtime.NewSchemeBuilder(corev1.AddToScheme, doguv3.AddToScheme)
	if err := builder.AddToScheme(scheme); err != nil {
		return fmt.Errorf("register target types: %w", err)
	}
	target, err := client.New(config, client.Options{Scheme: scheme})
	if err != nil {
		return fmt.Errorf("create target client: %w", err)
	}
	job.plan = &plan
	job.target = target
	return nil
}
