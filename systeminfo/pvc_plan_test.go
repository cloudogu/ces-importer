package systeminfo

import (
	"context"
	"testing"
	"time"

	"github.com/cloudogu/ces-exporter/discovery"
	"github.com/cloudogu/cesapp-lib/core"
	doguv2 "github.com/cloudogu/k8s-dogu-lib/v2/api/v2"
	"github.com/stretchr/testify/assert"
	"github.com/stretchr/testify/mock"
	"github.com/stretchr/testify/require"
	corev1 "k8s.io/api/core/v1"
	"k8s.io/apimachinery/pkg/api/resource"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
)

type fixedClaims struct {
	discovery.Discovery
	claims []discovery.Claim
	err    error
}

func (f fixedClaims) Inventory(context.Context, string, ...discovery.QueryOption) (discovery.Inventory, error) {
	return discovery.Inventory{Claims: f.claims}, f.err
}

func migrationResource(category discovery.Category, name string, claims ...string) discovery.Resource {
	owner := discovery.Owner{Type: discovery.OwnerDogu, Name: name, Category: category}
	if category == discovery.Component {
		owner.Type = discovery.OwnerComponent
	}
	r := discovery.Resource{Owner: owner, Version: "1.2.3", DoguName: "official/" + name, PVCs: []discovery.ResourcePVC{}}
	for _, claim := range claims {
		r.PVCs = append(r.PVCs, discovery.ResourcePVC{PVCName: claim, CapacityBytes: 20 << 30})
	}
	return r
}

func targetClaim(owner discovery.Resource, name string, gi int64) discovery.Claim {
	return discovery.Claim{ClaimKey: discovery.ClaimKey{OwnerType: owner.Type, OwnerName: owner.Name, PVCName: name}, CapacityBytes: gi << 30}
}

func resizeDogu(minimum string) *doguv2.Dogu {
	d := &doguv2.Dogu{}
	d.Spec.Resources.MinDataVolumeSize = resource.MustParse(minimum)
	return d
}

func resizePVC(capacity, request string) *corev1.PersistentVolumeClaim {
	pvc := &corev1.PersistentVolumeClaim{}
	pvc.Status.Capacity = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(capacity)}
	pvc.Spec.Resources.Requests = corev1.ResourceList{corev1.ResourceStorage: resource.MustParse(request)}
	return pvc
}

func fastResizePolling(t *testing.T) {
	t.Helper()
	interval, retries := waitSecondsBetweenRetries, maxRetries
	waitSecondsBetweenRetries, maxRetries = 0, 2
	t.Cleanup(func() { waitSecondsBetweenRetries, maxRetries = interval, retries })
}

func TestPVCPlannerMixedInventory(t *testing.T) {
	fastResizePolling(t)
	legacy := migrationResource(discovery.DoguV2, "redmine", "redmine")
	modern := migrationResource(discovery.DoguV3, "nexus", "data", "logs")
	component := migrationResource(discovery.Component, "database", "db")
	for _, valid := range []bool{true, false} {
		t.Run(map[bool]string{true: "only resize V2", false: "collect failures before writing"}[valid], func(t *testing.T) {
			ctx := t.Context()
			dogus, pvcs, repo := newMockDoguClient(t), newMockPvcClient(t), newMockDoguDescriptorRepo(t)
			repo.EXPECT().Get(ctx, mock.Anything).Return(&core.Dogu{Volumes: []core.Volume{{NeedsBackup: true}}}, nil)
			dogus.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizeDogu("10Gi"), nil)
			reads := 1
			size := int64(10)
			if valid {
				size, reads = 20, 2
				dogus.EXPECT().Update(ctx, mock.MatchedBy(func(d *doguv2.Dogu) bool { return d.Spec.Resources.MinDataVolumeSize.Value() == 20<<30 }), metav1.UpdateOptions{}).Return(resizeDogu("20Gi"), nil).Once()
			}
			pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC("10Gi", "10Gi"), nil).Times(reads)
			if valid {
				pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC("20Gi", "20Gi"), nil).Once()
			}
			target := fixedClaims{claims: []discovery.Claim{
				targetClaim(component, "db", size), targetClaim(legacy, "redmine", 10),
				targetClaim(modern, "data", size), targetClaim(modern, "logs", 40), targetClaim(modern, "extra", 0),
			}}
			planner := NewDoguVolumeResizer(dogus, pvcs, repo, nil).PVCPlanner(target, "ces")
			apply, err := planner(ctx, []discovery.Resource{legacy, modern, component})
			dogus.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
			if !valid {
				require.Nil(t, apply)
				for _, msg := range []string{"database", "db", "nexus", "data", "10Gi", "20Gi"} {
					require.ErrorContains(t, err, msg)
				}
				return
			}
			require.NoError(t, err)
			require.NoError(t, apply(ctx))
		})
	}
}

func TestPVCPlannerValidation(t *testing.T) {
	r := migrationResource(discovery.DoguV3, "nexus", "data")
	valid := targetClaim(r, "data", 20)
	other := targetClaim(migrationResource(discovery.Component, "nexus"), "data", 20)
	missing := migrationResource(discovery.DoguV3, "nexus", "data")
	missing.PVCs[0].CapacityBytes = 0
	for _, tc := range []struct {
		name   string
		source discovery.Resource
		target []discovery.Claim
		want   string
	}{
		{"wrong owner type", r, []discovery.Claim{other}, "missing target"},
		{"absent", r, nil, "missing target"},
		{"ambiguous target", r, []discovery.Claim{valid, valid}, "ambiguous"},
		{"ambiguous source", migrationResource(discovery.DoguV3, "nexus", "data", "data"), []discovery.Claim{valid}, "ambiguous"},
		{"missing name", migrationResource(discovery.DoguV3, "nexus", ""), nil, "missing source PVC name"},
		{"source capacity", missing, []discovery.Claim{valid}, "missing confirmed source"},
		{"target capacity", r, []discovery.Claim{targetClaim(r, "data", 0)}, "missing confirmed target"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			d := &DoguVolumeResizer{}
			apply, err := d.PVCPlanner(fixedClaims{claims: tc.target}, "ces")(t.Context(), []discovery.Resource{tc.source})
			require.Nil(t, apply)
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "doguv3 dogu/nexus")
		})
	}
	d := &DoguVolumeResizer{}
	_, err := d.PVCPlanner(fixedClaims{}, "ces")(t.Context(), nil)
	require.ErrorContains(t, err, "missing source resource inventory")
	outdated := r
	outdated.PVCs = nil
	apply, err := d.PVCPlanner(fixedClaims{}, "ces")(t.Context(), []discovery.Resource{outdated})
	require.Nil(t, apply)
	require.ErrorContains(t, err, "doguv3 dogu/nexus has no PVC list")
	_, err = d.PVCPlanner(fixedClaims{err: assert.AnError}, "ces")(t.Context(), []discovery.Resource{r})
	require.ErrorIs(t, err, assert.AnError)
}

func TestPVCPlannerSelection(t *testing.T) {
	ctx := t.Context()
	repo := newMockDoguDescriptorRepo(t)
	repo.EXPECT().Get(ctx, mock.Anything).Return(&core.Dogu{}, nil).Once()
	d := NewDoguVolumeResizer(nil, nil, repo, []string{"official/excluded"})
	apply, err := d.PVCPlanner(fixedClaims{}, "ces")(ctx, []discovery.Resource{
		migrationResource(discovery.DoguV2, "nginx", "nginx"),
		migrationResource(discovery.DoguV2, "stateless", "stateless"),
		migrationResource(discovery.DoguV3, "excluded", "skip"),
		migrationResource(discovery.Component, "empty"),
	})
	require.NoError(t, err)
	require.NoError(t, apply(ctx))
}

func TestV2ExistingExpansion(t *testing.T) {
	fastResizePolling(t)
	for _, tc := range []struct {
		name, minimum, capacity, request, after string
		timeout                                 bool
	}{
		{"pending dogu change", "20Gi", "10Gi", "10Gi", "20Gi", false},
		{"larger PVC request", "10Gi", "20Gi", "40Gi", "40Gi", false},
		{"larger dogu minimum", "40Gi", "10Gi", "20Gi", "40Gi", false},
		{"minimum reached but request pending", "20Gi", "20Gi", "40Gi", "20Gi", true},
		{"already done", "20Gi", "40Gi", "20Gi", "", false},
		{"only dogu minimum exceeds capacity", "40Gi", "20Gi", "20Gi", "", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dogus, pvcs := newMockDoguClient(t), newMockPvcClient(t)
			dogus.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizeDogu(tc.minimum), nil)
			pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC(tc.capacity, tc.request), nil).Once()
			if tc.after != "" {
				pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC(tc.after, tc.request), nil)
			}
			d := NewDoguVolumeResizer(dogus, pvcs, nil, nil)
			err := d.applyVolume(ctx, volumePair{owner: migrationResource(discovery.DoguV2, "redmine").Owner, name: "redmine", required: 20 << 30})
			if tc.timeout {
				require.ErrorContains(t, err, "timeout waiting for 40Gi")
				require.ErrorContains(t, err, "redmine")
			} else {
				require.NoError(t, err)
			}
		})
	}
}

func TestV2ExpansionStopsOnCancel(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	dogus, pvcs := newMockDoguClient(t), newMockPvcClient(t)
	dogus.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizeDogu("20Gi"), nil)
	pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC("10Gi", "10Gi"), nil).Once()
	d := NewDoguVolumeResizer(dogus, pvcs, nil, nil)
	err := d.applyVolume(ctx, volumePair{owner: migrationResource(discovery.DoguV2, "redmine").Owner, name: "redmine", required: 20 << 30})
	require.ErrorIs(t, err, context.Canceled)
	require.NotContains(t, err.Error(), "timeout")
}

func TestPVCPlannerV2Failures(t *testing.T) {
	legacy := migrationResource(discovery.DoguV2, "redmine", "redmine")
	target := fixedClaims{claims: []discovery.Claim{targetClaim(legacy, "redmine", 10)}}
	for _, tc := range []struct{ name, want string }{
		{"descriptor", "failed to get dogu"},
		{"dogu", "read target dogu"},
		{"minimum", "read configured minimum"},
		{"claim", "read target PVC"},
		{"capacity", "missing confirmed target capacity"},
		{"disappeared", "read target dogu"},
		{"rejected", "request expansion to 20Gi"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := t.Context()
			dogus, pvcs, repo := newMockDoguClient(t), newMockPvcClient(t), newMockDoguDescriptorRepo(t)
			planner := NewDoguVolumeResizer(dogus, pvcs, repo, nil).PVCPlanner(target, "ces")
			descriptor := repo.EXPECT().Get(ctx, mock.Anything)
			if tc.name == "descriptor" {
				descriptor.Return(nil, assert.AnError)
			} else {
				descriptor.Return(&core.Dogu{Volumes: []core.Volume{{NeedsBackup: true}}}, nil)
				dogu := dogus.EXPECT().Get(ctx, "redmine", metav1.GetOptions{})
				switch tc.name {
				case "dogu":
					dogu.Return(nil, assert.AnError)
				case "minimum":
					invalid := &doguv2.Dogu{}
					invalid.Spec.Resources.DataVolumeSize = "invalid"
					dogu.Return(invalid, nil)
				default:
					dogu.Return(resizeDogu("10Gi"), nil)
					claim := pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{})
					switch tc.name {
					case "claim":
						claim.Return(nil, assert.AnError)
					case "capacity":
						claim.Return(&corev1.PersistentVolumeClaim{}, nil)
					case "disappeared":
						dogu.Once()
						dogus.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(nil, assert.AnError)
						claim.Return(resizePVC("10Gi", "10Gi"), nil)
					case "rejected":
						claim.Return(resizePVC("10Gi", "10Gi"), nil)
						dogus.EXPECT().Update(ctx, mock.Anything, metav1.UpdateOptions{}).Return(nil, assert.AnError)
					}
				}
			}
			apply, err := planner(ctx, []discovery.Resource{legacy})
			if tc.name == "rejected" || tc.name == "disappeared" {
				require.NoError(t, err)
				err = apply(ctx)
			} else {
				require.Nil(t, apply)
			}
			require.ErrorContains(t, err, tc.want)
			require.ErrorContains(t, err, "redmine")
		})
	}
}

func TestPVCPlannerParallelExpansions(t *testing.T) {
	ctx := t.Context()
	dogus, pvcs, repo := newMockDoguClient(t), newMockPvcClient(t), newMockDoguDescriptorRepo(t)
	repo.EXPECT().Get(ctx, mock.Anything).Return(&core.Dogu{Volumes: []core.Volume{{NeedsBackup: true}}}, nil).Twice()
	var source []discovery.Resource
	var target fixedClaims
	started := make(chan string, 2)
	resume := make(chan struct{})
	for _, name := range []string{"redmine", "ldap"} {
		owner := migrationResource(discovery.DoguV2, name, name)
		source = append(source, owner)
		target.claims = append(target.claims, targetClaim(owner, name, 10))
		dogu := resizeDogu("10Gi")
		dogu.Name = name
		dogus.EXPECT().Get(ctx, name, metav1.GetOptions{}).Return(dogu, nil).Twice()
		pvcs.EXPECT().Get(ctx, name, metav1.GetOptions{}).Return(resizePVC("10Gi", "10Gi"), nil).Twice()
	}
	dogus.EXPECT().Update(ctx, mock.Anything, metav1.UpdateOptions{}).RunAndReturn(func(_ context.Context, d *doguv2.Dogu, _ metav1.UpdateOptions) (*doguv2.Dogu, error) {
		started <- d.Name
		<-resume
		return nil, assert.AnError
	}).Twice()
	apply, err := NewDoguVolumeResizer(dogus, pvcs, repo, nil).PVCPlanner(target, "ces")(ctx, source)
	require.NoError(t, err)
	done := make(chan error, 1)
	go func() { done <- apply(ctx) }()
	for range source {
		select {
		case <-started:
		case <-time.After(5 * time.Second):
			close(resume)
			t.Fatal("both updates must start before either completes")
		}
	}
	close(resume)
	err = <-done
	require.ErrorContains(t, err, "redmine")
	require.ErrorContains(t, err, "ldap")
}

func TestPVCPlannerPreservesConcurrentIncrease(t *testing.T) {
	fastResizePolling(t)
	ctx := t.Context()
	legacy := migrationResource(discovery.DoguV2, "redmine", "redmine")
	target := fixedClaims{claims: []discovery.Claim{targetClaim(legacy, "redmine", 10)}}
	dogus, pvcs, repo := newMockDoguClient(t), newMockPvcClient(t), newMockDoguDescriptorRepo(t)
	repo.EXPECT().Get(ctx, mock.Anything).Return(&core.Dogu{Volumes: []core.Volume{{NeedsBackup: true}}}, nil)
	dogus.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizeDogu("10Gi"), nil).Once()
	dogus.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizeDogu("40Gi"), nil).Once()
	pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC("10Gi", "10Gi"), nil).Twice()
	pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC("20Gi", "40Gi"), nil).Once()
	pvcs.EXPECT().Get(ctx, "redmine", metav1.GetOptions{}).Return(resizePVC("40Gi", "40Gi"), nil).Once()
	apply, err := NewDoguVolumeResizer(dogus, pvcs, repo, nil).PVCPlanner(target, "ces")(ctx, []discovery.Resource{legacy})
	require.NoError(t, err)
	require.NoError(t, apply(ctx))
	dogus.AssertNotCalled(t, "Update", mock.Anything, mock.Anything, mock.Anything)
}
