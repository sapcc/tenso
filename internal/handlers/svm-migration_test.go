// SPDX-FileCopyrightText: 2026 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package handlers_test

import (
	"os"
	"regexp"
	"testing"

	"github.com/sapcc/go-bits/must"
	"go.xyrillian.de/gg/assert"

	"github.com/sapcc/tenso/internal/test"
)

func TestSVMMigrationValidationSuccess(t *testing.T) {
	t.Setenv("TENSO_SERVICENOW_MAPPING_CONFIG_PATH", "fixtures/servicenow-mapping-config.json")
	regionRx := regexp.MustCompile("^[a-z]{2}-[a-z]{2}-[0-9]$")

	s := test.NewSetup(t,
		test.WithRoute("svm-migration-from-mcp.v1 -> svm-migration-to-servicenow.v1"),
	)
	vh := s.Config.EnabledRoutes[0].ValidationHandler

	sourcePayloadBytes := must.ReturnT(os.ReadFile("fixtures/svm-migration-from-mcp.v1.json"))(t)
	payloadInfo := must.ReturnT(vh.ValidatePayload(sourcePayloadBytes, regionRx))(t)
	assert.Equal(t, payloadInfo.Description, "storage-automation/ses-abc-123: Migrate SVM svm-001 in service cinder from cluster-a to cluster-b")
}

func TestSVMMigrationConversionToSNow(t *testing.T) {
	t.Setenv("TENSO_SERVICENOW_MAPPING_CONFIG_PATH", "fixtures/servicenow-mapping-config.json")

	s := test.NewSetup(t,
		test.WithRoute("svm-migration-from-mcp.v1 -> svm-migration-to-servicenow.v1"),
	)
	th := s.Config.EnabledRoutes[0].TranslationHandler

	sourcePayloadBytes := must.ReturnT(os.ReadFile("fixtures/svm-migration-from-mcp.v1.json"))(t)
	targetPayloadBytes := must.ReturnT(th.TranslatePayload(sourcePayloadBytes, nil))(t)
	expectTranslatedPayload(t, targetPayloadBytes, "fixtures/svm-migration-to-servicenow.v1.json")
}
