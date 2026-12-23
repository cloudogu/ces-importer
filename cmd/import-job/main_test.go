package main

import (
	"testing"

	"github.com/stretchr/testify/require"
	"k8s.io/client-go/rest"
)

func TestConfigurePlan(t *testing.T) {
	job := &ImportExecuter{}
	config := &rest.Config{Host: "https://target.example"}
	require.ErrorContains(t, configurePlan(job, "{", config), "invalid migration plan")
	require.Nil(t, job.plan)
	require.ErrorContains(t, configurePlan(job, "{}", &rest.Config{Host: "://invalid"}), "create target client")
	require.Nil(t, job.plan)
	require.NoError(t, configurePlan(job, `{"owners":[{"ownerType":"component","ownerName":"db"}]}`, config))
	require.NotNil(t, job.target)
	require.Equal(t, "db", job.plan.Owners[0].Name)
}
