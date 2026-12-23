package systeminfo

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strings"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/ces-importer/migration"
)

const (
	deploymentKind  = "Deployment"
	statefulSetKind = "StatefulSet"
)

type inventoryValidator struct {
	source func(context.Context) ([]discovery.Resource, error)
	target func(context.Context) ([]discovery.Resource, error)
}

// NewMultinodeValidator adds the required inventory check when the source is
// Multinode. Classic sources continue to use only the system information.
func NewMultinodeValidator(excludedDogus []string, source, target func(context.Context) ([]discovery.Resource, error)) *Validator {
	return &Validator{
		excludedDogus: excludedDogus,
		inventory: &inventoryValidator{
			source: source,
			target: target,
		},
	}
}

func (v *Validator) validateMultinodeSystem(ctx context.Context, exporterInfo, importerInfo *migration.SystemInfo) error {
	if v.inventory == nil {
		return errors.New("resource inventory is required for a Multinode source")
	}
	source, err := v.inventory.source(ctx)
	if errors.Is(err, migration.ErrLegacyExporter) {
		exporterInfo.LegacyExporter = true
		return v.doValidateSystemInfo(exporterInfo, importerInfo)
	}
	if err != nil {
		return fmt.Errorf("read source resource inventory: %w", err)
	}
	target, err := v.inventory.target(ctx)
	if err != nil {
		return fmt.Errorf("read target resource inventory: %w", err)
	}

	excluded := getExcludedDoguNames(v.excludedDogus)
	sourceDogus, err := indexDogus("source", source, excluded)
	if err != nil {
		return err
	}
	targetDogus, err := indexDogus("target", target, excluded)
	if err != nil {
		return err
	}
	err = errors.Join(
		v.validateDogus(&migration.SystemInfo{Dogus: targetDogus.v2}, &migration.SystemInfo{Dogus: sourceDogus.v2}),
		validateComponents(importerInfo, exporterInfo),
		compareV3Dogus(sourceDogus.v3, targetDogus.v3),
	)
	if err == nil {
		exporterInfo.Resources = source
		importerInfo.Resources = target
	}
	return err
}

type indexedDogus struct {
	v2 []migration.Dogu
	v3 map[string]v3Dogu
}

type v3Dogu struct {
	version   string
	workloads map[discovery.ResourceRef]int32
}

func indexDogus(side string, resources []discovery.Resource, excluded []string) (indexedDogus, error) {
	if resources == nil {
		return indexedDogus{}, fmt.Errorf("%s resource inventory must be an array", side)
	}
	dogus := indexedDogus{v3: make(map[string]v3Dogu)}
	seenOwners := map[discovery.OwnerType]map[string]bool{
		discovery.OwnerDogu:      {},
		discovery.OwnerComponent: {},
	}
	seenV2Names := make(map[string]bool)
	for _, resource := range resources {
		if !resource.Type.Valid() || strings.TrimSpace(resource.Name) == "" {
			return indexedDogus{}, fmt.Errorf("%s inventory has invalid resource identity %q %q", side, resource.Type, resource.Name)
		}
		if resource.Type == discovery.OwnerDogu && (slices.Contains(excluded, getDoguNameWithoutNamespace(resource.Name)) ||
			(resource.DoguName != "" && slices.Contains(excluded, getDoguNameWithoutNamespace(resource.DoguName)))) {
			continue
		}
		if seenOwners[resource.Type][resource.Name] {
			return indexedDogus{}, fmt.Errorf("%s inventory contains duplicate %s %q", side, resource.Type, resource.Name)
		}
		seenOwners[resource.Type][resource.Name] = true
		if strings.TrimSpace(resource.Version) == "" {
			return indexedDogus{}, fmt.Errorf("%s %s %q has no version in the resource inventory", side, resource.Type, resource.Name)
		}
		switch {
		case resource.Type == discovery.OwnerComponent:
			if resource.Category != discovery.Component {
				return indexedDogus{}, fmt.Errorf("%s component %q has invalid inventory category %q", side, resource.Name, resource.Category)
			}
		case resource.Category == discovery.DoguV2:
			if strings.TrimSpace(resource.DoguName) == "" {
				return indexedDogus{}, fmt.Errorf("%s V2 dogu %q has no doguName in the resource inventory", side, resource.Name)
			}
			name := getDoguNameWithoutNamespace(resource.DoguName)
			if seenV2Names[name] {
				return indexedDogus{}, fmt.Errorf("%s V2 dogu %q has an ambiguous normalized name %q", side, resource.Name, name)
			}
			seenV2Names[name] = true
			dogus.v2 = append(dogus.v2, migration.Dogu{Name: resource.DoguName, Version: resource.Version})
		case resource.Category == discovery.DoguV3:
			workloads, err := indexWorkloads(side, resource)
			if err != nil {
				return indexedDogus{}, err
			}
			dogus.v3[resource.Name] = v3Dogu{version: resource.Version, workloads: workloads}
		default:
			return indexedDogus{}, fmt.Errorf("%s dogu %q has invalid inventory category %q", side, resource.Name, resource.Category)
		}
	}
	return dogus, nil
}

func indexWorkloads(side string, dogu discovery.Resource) (map[discovery.ResourceRef]int32, error) {
	if dogu.Workloads == nil || *dogu.Workloads == nil {
		return nil, fmt.Errorf("%s V3 dogu %q has no workload list", side, dogu.Name)
	}
	workloads := make(map[discovery.ResourceRef]int32, len(*dogu.Workloads))
	for _, workload := range *dogu.Workloads {
		ref := workload.ResourceRef
		if (ref.Kind != deploymentKind && ref.Kind != statefulSetKind) || strings.TrimSpace(ref.Name) == "" {
			return nil, fmt.Errorf("%s V3 dogu %q has invalid workload identity %q %q", side, dogu.Name, ref.Kind, ref.Name)
		}
		if workload.DesiredReplicas == nil || *workload.DesiredReplicas < 0 {
			return nil, fmt.Errorf("%s V3 dogu %q workload %s %q has an invalid desired replica count", side, dogu.Name, ref.Kind, ref.Name)
		}
		if _, exists := workloads[ref]; exists {
			return nil, fmt.Errorf("%s V3 dogu %q has duplicate workload %s %q", side, dogu.Name, ref.Kind, ref.Name)
		}
		workloads[ref] = *workload.DesiredReplicas
	}
	return workloads, nil
}

func compareV3Dogus(source, target map[string]v3Dogu) error {
	var differences []error
	for _, name := range slices.Sorted(maps.Keys(source)) {
		dest, exists := target[name]
		if !exists {
			differences = append(differences, fmt.Errorf("V3 dogu %q is present in source and missing from target", name))
			continue
		}
		origin := source[name]
		if origin.version != dest.version {
			differences = append(differences, fmt.Errorf("V3 dogu %q version differs: source %q, target %q", name, origin.version, dest.version))
		}
		differences = append(differences, compareWorkloads(name, origin.workloads, dest.workloads)...)
	}
	for _, name := range slices.Sorted(maps.Keys(target)) {
		if _, exists := source[name]; !exists {
			differences = append(differences, fmt.Errorf("V3 dogu %q is present in target and missing from source", name))
		}
	}
	return errors.Join(differences...)
}

func compareWorkloads(dogu string, source, target map[discovery.ResourceRef]int32) []error {
	var differences []error
	for ref, sourceCount := range source {
		targetCount, exists := target[ref]
		switch {
		case !exists:
			differences = append(differences, fmt.Errorf("V3 dogu %q workload %s %q is present in source and missing from target", dogu, ref.Kind, ref.Name))
		case sourceCount != targetCount:
			differences = append(differences, fmt.Errorf("V3 dogu %q workload %s %q desired replica count differs: source %d, target %d", dogu, ref.Kind, ref.Name, sourceCount, targetCount))
		}
	}
	for ref := range target {
		if _, exists := source[ref]; !exists {
			differences = append(differences, fmt.Errorf("V3 dogu %q workload %s %q is present in target and missing from source", dogu, ref.Kind, ref.Name))
		}
	}
	slices.SortFunc(differences, func(a, b error) int { return strings.Compare(a.Error(), b.Error()) })
	return differences
}
