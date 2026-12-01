// SPDX-FileCopyrightText: 2022 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package synthetic

import (
	_ "embed"
	"fmt"
)

//go:embed helm-deployment-from-concourse.v1.json
var helmFromConcourseV1Payload []byte

//go:embed helm-deployment-from-greenhouse-plugin.v1.json
var helmFromGreenhousePluginV1Payload []byte

//go:embed infra-workflow-from-awx.v1.json
var infraWorkflowV1Payload []byte

//go:embed terraform-deployment-from-concourse.v1.json
var terraformV1Payload []byte

//go:embed active-directory-deployment-from-concourse.v1.json
var activeDirectoryV1Payload []byte

//go:embed active-directory-deployment-from-concourse.v2.json
var activeDirectoryV2Payload []byte

//go:embed svm-migration-from-mcp.v1.json
var svmMigrationV1Payload []byte

// Event returns a synthetic event for the given payload type, or an error if
// no synthetic event exists for this payload type. Synthetic events are
// intended to be used by cloud admins to test conversions and delivery paths.
func Event(payloadType string) ([]byte, error) {
	switch payloadType {
	case "helm-deployment-from-concourse.v1":
		return helmFromConcourseV1Payload, nil
	case "helm-deployment-from-greenhouse-plugin.v1":
		return helmFromGreenhousePluginV1Payload, nil
	case "infra-workflow-from-awx.v1":
		return infraWorkflowV1Payload, nil
	case "terraform-deployment-from-concourse.v1":
		return terraformV1Payload, nil
	case "active-directory-deployment-from-concourse.v1":
		return activeDirectoryV1Payload, nil
	case "active-directory-deployment-from-concourse.v2":
		return activeDirectoryV2Payload, nil
	case "svm-migration-from-mcp.v1":
		return svmMigrationV1Payload, nil
	default:
		return nil, fmt.Errorf("no synthetic event available for payload type %q", payloadType)
	}
}
