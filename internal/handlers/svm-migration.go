// SPDX-FileCopyrightText: 2026 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package handlers

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"text/template"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/sapcc/go-api-declarations/deployevent"
	"go.xyrillian.de/schwift/v2"

	"github.com/sapcc/tenso/internal/servicenow"
	"github.com/sapcc/tenso/internal/tenso"
)

//go:embed svm-migration-template.txt
var svmMigrationTemplate string

//nolint:dupl
func init() {
	tenso.ValidationHandlerRegistry.Add(func() tenso.ValidationHandler { return &svmMigrationValidator{} })
	tenso.DeliveryHandlerRegistry.Add(func() tenso.DeliveryHandler { return &svmMigrationToSwiftDeliverer{} })
	tenso.TranslationHandlerRegistry.Add(func() tenso.TranslationHandler { return &svmMigrationToSNowTranslator{} })
	tenso.DeliveryHandlerRegistry.Add(func() tenso.DeliveryHandler { return &svmMigrationToSNowDeliverer{} })
}

func migrationDescriptorOf(event deployevent.Event) (result string) {
	if event.SVMMigration != nil {
		m := event.SVMMigration
		return fmt.Sprintf("Migrate SVM %s in service %s from %s to %s",
			m.SVM, m.Service, m.SourceCluster.Name, m.TargetCluster.Name)
	}
	return "unknown operation for SVM migration"
}

func migrationFacilityDescriptorsOf(event deployevent.Event) (result string) {
	if event.MCP != nil {
		return fmt.Sprintf("%s/%s",
			event.MCP.Channel, event.MCP.SessionID,
		)
	}
	return "unknown deployment facility for SVM migration"
}

////////////////////////////////////////////////////////////////////////////////
// ValidationHandler

type svmMigrationValidator struct {
}

// Init implements the tenso.ValidationHandler interface.
func (h *svmMigrationValidator) Init(context.Context, *gophercloud.ProviderClient, gophercloud.EndpointOpts) error {
	return nil
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *svmMigrationValidator) PluginTypeID() string {
	return "svm-migration-from-mcp.v1"
}

// ValidatePayload implements the tenso.ValidationHandler interface.
func (h *svmMigrationValidator) ValidatePayload(payload []byte, regionRx *regexp.Regexp) (*tenso.PayloadInfo, error) {
	event, err := parseAndValidateDeployEvent(payload, regionRx)
	if err != nil {
		return nil, err
	}

	// check that the input combinations are valid
	err = checkActionCombination(event, actionSVMMigration, "SVM migration events")
	if err != nil {
		return nil, err
	}
	err = checkFacilityCombination(event, facilityMCP, "SVM migration events")
	if err != nil {
		return nil, err
	}

	if !event.SVMMigration.Outcome.IsKnownInputValue() {
		return nil, fmt.Errorf(`invalid value for field svm_migration.outcome: %q`, event.SVMMigration.Outcome)
	}
	if event.SVMMigration.Summary == "" {
		return nil, errors.New("svm_migration.summary may not be empty")
	}
	if event.SVMMigration.Service == "" {
		return nil, errors.New("svm_migration.service may not be empty")
	}
	if event.SVMMigration.SVM == "" {
		return nil, errors.New("svm_migration.svm may not be empty")
	}
	if event.SVMMigration.Requester.ID == "" || !sapUserIDRx.MatchString(event.SVMMigration.Requester.ID) {
		return nil, errors.New("svm_migration.requester.id must be a valid user ID")
	}
	if event.SVMMigration.Requester.Name == "" {
		return nil, errors.New("svm_migration.requester.name may not be empty")
	}
	if event.SVMMigration.SourceCluster.Name == "" {
		return nil, errors.New("svm_migration.source_cluster.name may not be empty")
	}
	if event.SVMMigration.TargetCluster.Name == "" {
		return nil, errors.New("svm_migration.target_cluster.name may not be empty")
	}
	if event.SVMMigration.StartedAt.IsZero() {
		return nil, errors.New("svm_migration.started_at may not be empty")
	}
	if event.SVMMigration.FinishedAt.IsZero() && event.SVMMigration.Outcome == deployevent.OutcomeSucceeded {
		return nil, fmt.Errorf("svm_migration.finished_at may not be empty for outcome %q", event.SVMMigration.Outcome)
	}

	return &tenso.PayloadInfo{
		Description: fmt.Sprintf("%s: %s",
			migrationFacilityDescriptorsOf(event),
			migrationDescriptorOf(event),
		),
	}, nil
}

////////////////////////////////////////////////////////////////////////////////
// DeliveryHandler for Swift

type svmMigrationToSwiftDeliverer struct {
	Container *schwift.Container
}

// Init implements the tenso.DeliveryHandler interface.
func (h *svmMigrationToSwiftDeliverer) Init(ctx context.Context, pc *gophercloud.ProviderClient, eo gophercloud.EndpointOpts) (err error) {
	h.Container, err = tenso.InitializeSwiftDelivery(ctx, pc, eo, "TENSO_SVM_MIGRATION_SWIFT_CONTAINER")
	return err
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *svmMigrationToSwiftDeliverer) PluginTypeID() string {
	return "svm-migration-to-swift.v1"
}

// DeliverPayload implements the tenso.DeliveryHandler interface.
func (h *svmMigrationToSwiftDeliverer) DeliverPayload(ctx context.Context, payload []byte, routingInfo map[string]string) (*tenso.DeliveryLog, error) {
	event, err := jsonUnmarshalStrict[deployevent.Event](payload)
	if err != nil {
		return nil, err
	}

	objectName := fmt.Sprintf("%s/%s/%s/%s.json",
		migrationFacilityDescriptorsOf(event),
		event.SVMMigration.SVM,
		string(event.CombinedOutcome()),
		event.RecordedAt.Format(time.RFC3339),
	)
	return nil, h.Container.Object(objectName).Upload(ctx, bytes.NewReader(payload), nil, nil)
}

////////////////////////////////////////////////////////////////////////////////
// TranslationHandler for SNow

type svmMigrationToSNowTranslator struct {
	Mapping servicenow.MappingConfiguration
}

// Init implements the tenso.TranslationHandler interface.
func (h *svmMigrationToSNowTranslator) Init(ctx context.Context, pc *gophercloud.ProviderClient, eo gophercloud.EndpointOpts) (err error) {
	h.Mapping, err = servicenow.LoadMappingConfiguration("TENSO_SERVICENOW_MAPPING_CONFIG_PATH")
	return err
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *svmMigrationToSNowTranslator) PluginTypeID() string {
	return "svm-migration-from-mcp.v1->svm-migration-to-servicenow.v1"
}

// TranslatePayload implements the tenso.TranslationHandler interface.
func (h *svmMigrationToSNowTranslator) TranslatePayload(payload []byte, routingInfo map[string]string) ([]byte, error) {
	event, err := jsonUnmarshalStrict[deployevent.Event](payload)
	if err != nil {
		return nil, err
	}

	funcMap := template.FuncMap{
		"marshalPretty": func(v any) string {
			b, err := json.MarshalIndent(v, "", "  ")
			if err != nil {
				return fmt.Sprintf("%#v", v)
			}
			return string(b)
		},
		"prettyPrintJSONRawMessage": func(v json.RawMessage) string {
			var b bytes.Buffer
			err := json.Indent(&b, v, "", "  ")
			if err != nil {
				return string(v)
			}
			return b.String()
		},
	}

	tmpl, err := template.New("svm-migration-template.txt").Funcs(funcMap).Parse(svmMigrationTemplate)
	if err != nil {
		return nil, err
	}
	var buf bytes.Buffer
	err = tmpl.Execute(&buf, event.SVMMigration)
	if err != nil {
		return nil, err
	}
	chg := servicenow.Change{
		StartedAt:   event.CombinedStartDate(),
		EndedAt:     event.RecordedAt,
		Outcome:     event.CombinedOutcome(),
		Summary:     migrationDescriptorOf(event),
		Executee:    event.SVMMigration.Requester.ID,
		Description: buf.String(),
		Region:      event.Region,
	}

	return chg.Serialize(h.Mapping, h.Mapping.SVMMigration, routingInfo)
}

////////////////////////////////////////////////////////////////////////////////
// DeliveryHandler for SNow

type svmMigrationToSNowDeliverer struct {
	Mapping servicenow.MappingConfiguration
}

// Init implements the tenso.DeliveryHandler interface.
func (h *svmMigrationToSNowDeliverer) Init(ctx context.Context, pc *gophercloud.ProviderClient, eo gophercloud.EndpointOpts) (err error) {
	h.Mapping, err = servicenow.LoadMappingConfiguration("TENSO_SERVICENOW_MAPPING_CONFIG_PATH")
	return err
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *svmMigrationToSNowDeliverer) PluginTypeID() string {
	return "svm-migration-to-servicenow.v1"
}

// DeliverPayload implements the tenso.DeliveryHandler interface.
func (h *svmMigrationToSNowDeliverer) DeliverPayload(ctx context.Context, payload []byte, routingInfo map[string]string) (*tenso.DeliveryLog, error) {
	return h.Mapping.Endpoints.DeliverChangePayload(ctx, payload, routingInfo)
}
