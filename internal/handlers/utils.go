// SPDX-FileCopyrightText: 2022 SAP SE or an SAP affiliate company
// SPDX-License-Identifier: Apache-2.0

package handlers

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"sort"
	"strings"

	"github.com/sapcc/go-api-declarations/deployevent"
)

func jsonUnmarshalStrict[T any](payload []byte) (T, error) {
	var data T
	dec := json.NewDecoder(bytes.NewReader(payload))
	dec.DisallowUnknownFields()
	err := dec.Decode(&data)
	return data, err
}

////////////////////////////////////////////////////////////////////////////////
// shared functions for deployevent.Event (used by all event types)

// actionBitfield is a bitfield enumerating permissible action combinations
type actionBitfield uint8

const (
	actionHelmRelease actionBitfield = 1 << iota
	actionTerraformRun
	actionActiveDirectoryDeployment
	actionSVMMigration
)

// facilityBitfield is a bitfield enumerating permissible facility combinations
type facilityBitfield uint8

const (
	facilityPipeline facilityBitfield = 1 << iota
	facilityGreenhousePlugin
	facilityMCP
)

func checkActionCombination(e deployevent.Event, actions actionBitfield, eventType string) error {
	helmRequested := (actions & actionHelmRelease) == actionHelmRelease
	terraformRequested := (actions & actionTerraformRun) == actionTerraformRun
	adRequested := (actions & actionActiveDirectoryDeployment) == actionActiveDirectoryDeployment
	svmMigrationRequested := (actions & actionSVMMigration) == actionSVMMigration

	if helmRequested && len(e.HelmReleases) == 0 {
		return errors.New("helm-release[] may not be empty for " + eventType)
	}
	if !helmRequested && len(e.HelmReleases) != 0 {
		return errors.New("helm-release[] may not be set for " + eventType)
	}
	if terraformRequested && len(e.TerraformRuns) == 0 {
		return errors.New("terraform-runs[] may not be empty for " + eventType)
	}
	if !terraformRequested && len(e.TerraformRuns) != 0 {
		return errors.New("terraform-runs[] may not be set for " + eventType)
	}
	if adRequested && e.ADDeployment == nil {
		return errors.New("active-directory-deployment may not be empty for " + eventType)
	}
	if !adRequested && e.ADDeployment != nil {
		return errors.New("active-directory-deployment may not be set for " + eventType)
	}
	if svmMigrationRequested && e.SVMMigration == nil {
		return errors.New("svm_migration may not be empty for " + eventType)
	}
	if !svmMigrationRequested && e.SVMMigration != nil {
		return errors.New("svm_migration may not be set for " + eventType)
	}
	return nil
}

func checkFacilityCombination(e deployevent.Event, facilities facilityBitfield, eventType string) error {
	pipelineRequested := (facilities & facilityPipeline) == facilityPipeline
	greenhouseRequested := (facilities & facilityGreenhousePlugin) == facilityGreenhousePlugin
	mcpRequested := (facilities & facilityMCP) == facilityMCP

	if pipelineRequested && e.Pipeline == nil {
		return errors.New("pipeline may not be empty for " + eventType)
	}
	if !pipelineRequested && e.Pipeline != nil {
		return errors.New("pipeline may not be set for " + eventType)
	}
	if greenhouseRequested && e.GreenhousePlugin == nil {
		return errors.New("greenhouse_plugin may not be empty for " + eventType)
	}
	if !greenhouseRequested && e.GreenhousePlugin != nil {
		return errors.New("greenhouse_plugin may not be set for " + eventType)
	}
	if mcpRequested && e.MCP == nil {
		return errors.New("mcp may not be empty for " + eventType)
	}
	if !mcpRequested && e.MCP != nil {
		return errors.New("mcp may not be set for " + eventType)
	}
	return nil
}

func isClusterLocatedInRegion(cluster, region string) bool {
	if cluster == "k-master" {
		return region == "eu-nl-1"
	}
	if strings.HasSuffix(cluster, "-ora-1") {
		return region == "ora"
	}
	qaClusters := map[string]struct{}{
		"a-qa-de-100": {},
		"a-qa-de-200": {},
		"g-qa-de-100": {},
		"g-qa-de-200": {},
		"m-qa-de-100": {},
		"m-qa-de-200": {},
	}
	if _, ok := qaClusters[cluster]; ok {
		return region == "qa-de-1"
	}
	return strings.HasSuffix(cluster, region)
}

var (
	gitCommitRx   = regexp.MustCompile(`^[0-9a-f]{40}$`)                  // SHA-1 digest with lower-case digits
	buildNumberRx = regexp.MustCompile(`^[1-9][0-9]*(?:\.[1-9][0-9]*)?$`) // e.g. "23" or "42.1"
	sapUserIDRx   = regexp.MustCompile(`^(?:C[0-9]{7}|[DI][0-9]{6})$`)    // e.g. "D123456" or "C1234567"
)

func parseAndValidateDeployEvent(payload []byte, regionRx *regexp.Regexp) (deployevent.Event, error) {
	event, err := jsonUnmarshalStrict[deployevent.Event](payload)
	if err != nil {
		return deployevent.Event{}, err
	}

	if !regionRx.MatchString(event.Region) {
		return event, fmt.Errorf(`value for field region is invalid: %q`, event.Region)
	}
	if event.RecordedAt == nil {
		return event, errors.New("value for field recorded_at is missing")
	}

	for repoName, repoInfo := range event.GitRepos {
		if !gitCommitRx.MatchString(repoInfo.CommitID) {
			return event, fmt.Errorf(`value for field git[%q].commit-id is invalid: %q`, repoName, repoInfo.CommitID)
		}
	}

	// first, checks that only apply to the pipeline section of the event
	if event.Pipeline != nil {
		// TODO: Can we validate values for TeamName by providing a set of valid values in env?
		if !buildNumberRx.MatchString(event.Pipeline.BuildNumber) {
			return event, fmt.Errorf("field pipeline.build-number is invalid: %q", event.Pipeline.BuildNumber)
		}
		_, err = url.Parse(event.Pipeline.BuildURL)
		if err != nil {
			return event, fmt.Errorf("field pipeline.build-url is invalid: %q", event.Pipeline.BuildURL)
		}
		if event.Pipeline.JobName == "" {
			return event, fmt.Errorf("field pipeline.job is invalid: %q", event.Pipeline.JobName)
		}
		if event.Pipeline.PipelineName == "" {
			return event, fmt.Errorf("field pipeline.name is invalid: %q", event.Pipeline.PipelineName)
		}
		if event.Pipeline.TeamName == "" {
			return event, fmt.Errorf("field pipeline.team is invalid: %q", event.Pipeline.TeamName)
		}
		if event.Pipeline.CreatedBy != "" && !sapUserIDRx.MatchString(event.Pipeline.CreatedBy) {
			return event, fmt.Errorf("field pipeline.created-by is invalid: %q", event.Pipeline.CreatedBy)
		}
	}

	// checks for greenhouse
	if event.GreenhousePlugin != nil {
		if event.GreenhousePlugin.OrganizationName == "" {
			return event, fmt.Errorf("field greenhouse_plugin.org is invalid: %q", event.GreenhousePlugin.OrganizationName)
		}
		if event.GreenhousePlugin.Name == "" {
			return event, fmt.Errorf("field greenhouse_plugin.name is invalid: %q", event.GreenhousePlugin.Name)
		}
		if event.GreenhousePlugin.Version == "" {
			return event, fmt.Errorf("field greenhouse_plugin.version is invalid: %q", event.GreenhousePlugin.Version)
		}
		if event.GreenhousePlugin.Owner == "" {
			return event, fmt.Errorf("field greenhouse_plugin.owned_by is invalid: %q", event.GreenhousePlugin.Owner)
		}
	}

	// checks for mcp
	if event.MCP != nil {
		if event.MCP.Channel == "" {
			return event, fmt.Errorf("field mcp.channel is invalid: %q", event.MCP.Channel)
		}
		if event.MCP.SessionID == "" {
			return event, fmt.Errorf("field mcp.session_id is invalid: %q", event.MCP.SessionID)
		}
	}

	return event, nil
}

func inputDescriptorsOf(event deployevent.Event) (result []string) {
	var imageVersions []string
	for _, rel := range event.HelmReleases {
		if rel.ImageVersion != "" {
			imageVersions = append(imageVersions, fmt.Sprintf("%s %s", rel.Name, rel.ImageVersion))
		}
	}

	var gitVersions []string
	for name, repo := range event.GitRepos {
		// `name` is the name of this resource from which the Git repository was
		// pulled, which can be readable like `helm-charts.git` or `secrets.git`,
		// but sometimes is nonsensical without context (e.g. `qa-de-1.git` for a
		// checkout of `secrets.git` with path filter on qa-de-1 values), so we're
		// only using it if we don't have a better alternative
		readableName := name
		if repo.RemoteURL != "" {
			// our preference is to take the basename from the remote URL, e.g.
			//        remoteURL = "https://github.com/sapcc/helm-charts/"
			//  -> readableName = "helm-charts.git"
			remoteURL, err := url.Parse(repo.RemoteURL)
			if err == nil {
				readableName = strings.TrimSuffix(path.Base(strings.TrimSuffix(remoteURL.Path, "/")), ".git")
			}
		}
		if !strings.HasSuffix(readableName, ".git") {
			readableName += ".git"
		}

		gitVersions = append(gitVersions, fmt.Sprintf("%s %s", readableName, repo.CommitID))
	}
	sort.Strings(gitVersions) // for test reproducibility

	return append(imageVersions, gitVersions...)
}
