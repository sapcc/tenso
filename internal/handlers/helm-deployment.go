// SPDX-FileCopyrightText: 2022 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net"
	"regexp"
	"strings"
	"time"

	"github.com/gophercloud/gophercloud/v2"
	"github.com/sapcc/go-api-declarations/deployevent"
	"github.com/sapcc/go-bits/must"
	"github.com/sapcc/go-bits/osext"
	"github.com/sapcc/go-bits/regexpext"
	"go.xyrillian.de/schwift/v2"

	"github.com/sapcc/tenso/internal/servicenow"
	"github.com/sapcc/tenso/internal/tenso"
)

//nolint:dupl
func init() {
	tenso.ValidationHandlerRegistry.Add(func() tenso.ValidationHandler { return &helmConcourseDeploymentValidator{} })
	tenso.ValidationHandlerRegistry.Add(func() tenso.ValidationHandler { return &helmGreenhouseDeploymentValidator{} })
	tenso.DeliveryHandlerRegistry.Add(func() tenso.DeliveryHandler { return &helmDeploymentToElkDeliverer{} })
	tenso.DeliveryHandlerRegistry.Add(func() tenso.DeliveryHandler { return &helmDeploymentToSwiftDeliverer{} })
	tenso.TranslationHandlerRegistry.Add(func() tenso.TranslationHandler { return &helmConcourseDeploymentToSNowTranslator{} })
	tenso.TranslationHandlerRegistry.Add(func() tenso.TranslationHandler { return &helmGreenhouseDeploymentToSNowTranslator{} })
	tenso.DeliveryHandlerRegistry.Add(func() tenso.DeliveryHandler { return &helmDeploymentToSNowDeliverer{} })
}

func releaseDescriptorsOf(event deployevent.Event, sep string) (result []string) {
	for _, hr := range event.HelmReleases {
		result = append(result, fmt.Sprintf("%s%s%s", hr.Name, sep, hr.Cluster))
	}
	return
}

func deploymentFacilityDescriptorsOf(event deployevent.Event) (result string) {
	if event.Pipeline != nil {
		return fmt.Sprintf("%s/%s",
			event.Pipeline.TeamName, event.Pipeline.PipelineName,
		)
	}
	if event.GreenhousePlugin != nil {
		return fmt.Sprintf("%s/%s",
			event.GreenhousePlugin.OrganizationName, event.GreenhousePlugin.Name,
		)
	}
	return "unknown deployment facility for helm"
}

////////////////////////////////////////////////////////////////////////////////
// Helm Concourse ValidationHandler

type helmConcourseDeploymentValidator struct {
	clusterRx *regexp.Regexp
	facility  facilityBitfield
}

// Init implements the tenso.ValidationHandler interface.
func (h *helmConcourseDeploymentValidator) Init(context.Context, *gophercloud.ProviderClient, gophercloud.EndpointOpts) error {
	clusterRxEnvVar := "TENSO_HELM_DEPLOYMENT_CLUSTER_REGEX"
	clusterRxString, err := osext.NeedGetenv(clusterRxEnvVar)
	if err != nil {
		return err
	}
	h.clusterRx, err = regexpext.BoundedRegexp(clusterRxString).Regexp()
	if err != nil {
		return fmt.Errorf("while compiling %s: %w", clusterRxEnvVar, err)
	}

	h.facility = facilityPipeline
	return nil
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *helmConcourseDeploymentValidator) PluginTypeID() string {
	return "helm-deployment-from-concourse.v1"
}

// ValidatePayload implements the tenso.ValidationHandler interface.
func (h *helmConcourseDeploymentValidator) ValidatePayload(payload []byte, regionRx *regexp.Regexp) (*tenso.PayloadInfo, error) {
	event, err := parseAndValidateDeployEvent(payload, regionRx)
	if err != nil {
		return nil, err
	}

	// check that the input combinations are valid
	err = checkActionCombination(event, actionHelmRelease, "helm deployment events")
	if err != nil {
		return nil, err
	}
	err = checkFacilityCombination(event, h.facility, "helm deployment events")
	if err != nil {
		return nil, err
	}

	for idx, relInfo := range event.HelmReleases {
		if relInfo == nil {
			return nil, fmt.Errorf(`helm-release[%d] may not be nil`, idx)
		}
		// TODO: Can we do regex matches to validate the contents of Name, Namespace, ChartID, ChartPath?
		if relInfo.Name == "" {
			return nil, fmt.Errorf(`invalid value for field helm-release[].name: %q`, relInfo.Name)
		}
		if !relInfo.Outcome.IsKnownInputValue() {
			return nil, fmt.Errorf(`in helm-release %q: invalid value for field outcome: %q`, relInfo.Name, relInfo.Outcome)
		}
		if relInfo.ChartID == "" && relInfo.ChartPath == "" {
			return nil, fmt.Errorf(`in helm-release %q: chart-id and chart-path can not both be empty`, relInfo.Name)
		}
		if relInfo.ChartID != "" && relInfo.ChartPath != "" {
			return nil, fmt.Errorf(`in helm-release %q: chart-id and chart-path can not both be set`, relInfo.Name)
		}
		if !h.clusterRx.MatchString(relInfo.Cluster) {
			return nil, fmt.Errorf(`in helm-release %q: invalid value for field cluster: %q`, relInfo.Name, relInfo.Cluster)
		}
		if !isClusterLocatedInRegion(relInfo.Cluster, event.Region) {
			return nil, fmt.Errorf(`in helm-release %q: cluster %q is not in region %q`, relInfo.Name, relInfo.Cluster, event.Region)
		}
		if relInfo.Namespace == "" {
			return nil, fmt.Errorf(`in helm-release %q: invalid value for field namespace: %q`, relInfo.Name, relInfo.Namespace)
		}
		if relInfo.StartedAt == nil && relInfo.Outcome != deployevent.OutcomeNotDeployed {
			return nil, fmt.Errorf(`in helm-release %q: field started-at must be set for outcome %q`, relInfo.Name, relInfo.Outcome)
		}
		if relInfo.StartedAt != nil && relInfo.Outcome == deployevent.OutcomeNotDeployed {
			return nil, fmt.Errorf(`in helm-release %q: field started-at may not be set for outcome %q`, relInfo.Name, relInfo.Outcome)
		}
		if relInfo.FinishedAt == nil && (relInfo.Outcome != deployevent.OutcomeNotDeployed && relInfo.Outcome != deployevent.OutcomeHelmUpgradeFailed) {
			return nil, fmt.Errorf(`in helm-release %q: field finished-at must be set for outcome %q`, relInfo.Name, relInfo.Outcome)
		}
		if relInfo.FinishedAt != nil && (relInfo.Outcome == deployevent.OutcomeNotDeployed || relInfo.Outcome == deployevent.OutcomeHelmUpgradeFailed) {
			return nil, fmt.Errorf(`in helm-release %q: field finished-at may not be set for outcome %q`, relInfo.Name, relInfo.Outcome)
		}
	}

	return &tenso.PayloadInfo{
		Description: fmt.Sprintf("%s: deploy %s",
			deploymentFacilityDescriptorsOf(event),
			strings.Join(releaseDescriptorsOf(event, " to "), " and "),
		),
	}, nil
}

////////////////////////////////////////////////////////////////////////////////
// Helm Greenhouse ValidationHandler

type helmGreenhouseDeploymentValidator struct {
	helmConcourseDeploymentValidator
}

// Init implements the tenso.ValidationHandler interface.
func (h *helmGreenhouseDeploymentValidator) Init(context.Context, *gophercloud.ProviderClient, gophercloud.EndpointOpts) error {
	h.clusterRx = must.Return(regexpext.BoundedRegexp(`\S{1,40}`).Regexp())

	h.facility = facilityGreenhousePlugin
	return nil
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *helmGreenhouseDeploymentValidator) PluginTypeID() string {
	return "helm-deployment-from-greenhouse-plugin.v1"
}

// ValidatePayload is the same, just with differently set variables.

////////////////////////////////////////////////////////////////////////////////
// DeliveryHandler for ELK

// helmDeploymentToElkDeliverer is a tenso.DeliveryHandler.
type helmDeploymentToElkDeliverer struct {
	LogstashHost string
}

// Init implements the tenso.DeliveryHandler interface.
func (h *helmDeploymentToElkDeliverer) Init(context.Context, *gophercloud.ProviderClient, gophercloud.EndpointOpts) error {
	var err error
	h.LogstashHost, err = osext.NeedGetenv("TENSO_HELM_DEPLOYMENT_LOGSTASH_HOST")
	if err != nil {
		return err
	}
	_, _, err = net.SplitHostPort(h.LogstashHost)
	if err != nil {
		return fmt.Errorf(`expected TENSO_HELM_DEPLOYMENT_LOGSTASH_HOST to look like "host:port", but got %q`,
			h.LogstashHost)
	}
	return nil
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *helmDeploymentToElkDeliverer) PluginTypeID() string {
	return "helm-deployment-to-elk.v1"
}

// DeliverPayload implements the tenso.DeliveryHandler interface.
func (h *helmDeploymentToElkDeliverer) DeliverPayload(_ context.Context, payload []byte, routingInfo map[string]string) (*tenso.DeliveryLog, error) {
	// Logstash wants everything on one line, so ensure we don't have unnecessary whitespace in the payload
	var buf bytes.Buffer
	err := json.Compact(&buf, payload)
	if err != nil {
		return nil, err
	}
	err = buf.WriteByte('\n')
	if err != nil {
		return nil, err
	}
	payload = buf.Bytes()

	// deliver payload to Logstash
	conn, err := net.Dial("tcp", h.LogstashHost)
	if err != nil {
		return nil, err
	}
	_, err = conn.Write(payload)
	if err != nil {
		return nil, err
	}
	return nil, conn.Close()
}

////////////////////////////////////////////////////////////////////////////////
// DeliveryHandler for Swift

type helmDeploymentToSwiftDeliverer struct {
	Container *schwift.Container
}

// Init implements the tenso.DeliveryHandler interface.
func (h *helmDeploymentToSwiftDeliverer) Init(ctx context.Context, pc *gophercloud.ProviderClient, eo gophercloud.EndpointOpts) (err error) {
	h.Container, err = tenso.InitializeSwiftDelivery(ctx, pc, eo, "TENSO_HELM_DEPLOYMENT_SWIFT_CONTAINER")
	return err
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *helmDeploymentToSwiftDeliverer) PluginTypeID() string {
	return "helm-deployment-to-swift.v1"
}

// DeliverPayload implements the tenso.DeliveryHandler interface.
func (h *helmDeploymentToSwiftDeliverer) DeliverPayload(ctx context.Context, payload []byte, routingInfo map[string]string) (*tenso.DeliveryLog, error) {
	event, err := jsonUnmarshalStrict[deployevent.Event](payload)
	if err != nil {
		return nil, err
	}

	objectName := fmt.Sprintf("%s/%s/%s/%s.json",
		deploymentFacilityDescriptorsOf(event),
		strings.Join(releaseDescriptorsOf(event, "_"), ","),
		string(event.CombinedOutcome()),
		event.RecordedAt.Format(time.RFC3339),
	)
	return nil, h.Container.Object(objectName).Upload(ctx, bytes.NewReader(payload), nil, nil)
}

////////////////////////////////////////////////////////////////////////////////
// Helm Concourse TranslationHandler for SNow

type helmConcourseDeploymentToSNowTranslator struct {
	Mapping servicenow.MappingConfiguration
}

// Init implements the tenso.TranslationHandler interface.
func (h *helmConcourseDeploymentToSNowTranslator) Init(ctx context.Context, pc *gophercloud.ProviderClient, eo gophercloud.EndpointOpts) (err error) {
	h.Mapping, err = servicenow.LoadMappingConfiguration("TENSO_SERVICENOW_MAPPING_CONFIG_PATH")
	return err
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *helmConcourseDeploymentToSNowTranslator) PluginTypeID() string {
	return "helm-deployment-from-concourse.v1->helm-deployment-to-servicenow.v1"
}

// TranslatePayload implements the tenso.TranslationHandler interface.
func (h *helmConcourseDeploymentToSNowTranslator) TranslatePayload(payload []byte, routingInfo map[string]string) ([]byte, error) {
	event, err := jsonUnmarshalStrict[deployevent.Event](payload)
	if err != nil {
		return nil, err
	}

	releaseDesc := strings.Join(releaseDescriptorsOf(event, " to "), ", ")
	inputDesc := strings.Join(inputDescriptorsOf(event), ", ")
	chg := servicenow.Change{
		StartedAt:   event.CombinedStartDate(),
		EndedAt:     event.RecordedAt,
		Outcome:     event.CombinedOutcome(),
		Summary:     "Deploy " + releaseDesc + " using Concourse",
		Description: fmt.Sprintf("Deployed %s with versions: %s\nDeployment log: %s\n\nOutcome: %s", releaseDesc, inputDesc, event.Pipeline.BuildURL, string(event.CombinedOutcome())),
		Executee:    event.Pipeline.CreatedBy, // NOTE: can be empty
		Region:      event.Region,
	}

	return chg.Serialize(h.Mapping, h.Mapping.HelmDeployment, routingInfo)
}

////////////////////////////////////////////////////////////////////////////////
// Helm Greenhouse TranslationHandler for SNow

type helmGreenhouseDeploymentToSNowTranslator struct {
	Mapping servicenow.MappingConfiguration
}

// Init implements the tenso.TranslationHandler interface.
func (h *helmGreenhouseDeploymentToSNowTranslator) Init(ctx context.Context, pc *gophercloud.ProviderClient, eo gophercloud.EndpointOpts) (err error) {
	h.Mapping, err = servicenow.LoadMappingConfiguration("TENSO_SERVICENOW_MAPPING_CONFIG_PATH")
	return err
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *helmGreenhouseDeploymentToSNowTranslator) PluginTypeID() string {
	return "helm-deployment-from-greenhouse-plugin.v1->helm-deployment-to-servicenow.v1"
}

// TranslatePayload implements the tenso.TranslationHandler interface.
func (h *helmGreenhouseDeploymentToSNowTranslator) TranslatePayload(payload []byte, routingInfo map[string]string) ([]byte, error) {
	event, err := jsonUnmarshalStrict[deployevent.Event](payload)
	if err != nil {
		return nil, err
	}

	releaseDesc := strings.Join(releaseDescriptorsOf(event, " to "), ", ")
	inputDesc := strings.Join(inputDescriptorsOf(event), ", ")
	chg := servicenow.Change{
		StartedAt:   event.CombinedStartDate(),
		EndedAt:     event.RecordedAt,
		Outcome:     event.CombinedOutcome(),
		Summary:     "Deploy " + releaseDesc + " using Greenhouse",
		Description: fmt.Sprintf("Deployed %s with versions: %s\nGreenhouse plugin: %s@%s (Owner:%s)\n\nOutcome: %s", releaseDesc, inputDesc, deploymentFacilityDescriptorsOf(event), event.GreenhousePlugin.Version, event.GreenhousePlugin.Owner, string(event.CombinedOutcome())),
		Region:      event.Region,
	}

	return chg.Serialize(h.Mapping, h.Mapping.HelmDeployment, routingInfo)
}

////////////////////////////////////////////////////////////////////////////////
// DeliveryHandler for SNow

type helmDeploymentToSNowDeliverer struct {
	Mapping servicenow.MappingConfiguration
}

// Init implements the tenso.DeliveryHandler interface.
func (h *helmDeploymentToSNowDeliverer) Init(ctx context.Context, pc *gophercloud.ProviderClient, eo gophercloud.EndpointOpts) (err error) {
	h.Mapping, err = servicenow.LoadMappingConfiguration("TENSO_SERVICENOW_MAPPING_CONFIG_PATH")
	return err
}

// PluginTypeID implements the pluggable.Plugin interface.
func (h *helmDeploymentToSNowDeliverer) PluginTypeID() string {
	return "helm-deployment-to-servicenow.v1"
}

// DeliverPayload implements the tenso.DeliveryHandler interface.
func (h *helmDeploymentToSNowDeliverer) DeliverPayload(ctx context.Context, payload []byte, routingInfo map[string]string) (*tenso.DeliveryLog, error) {
	return h.Mapping.Endpoints.DeliverChangePayload(ctx, payload, routingInfo)
}
