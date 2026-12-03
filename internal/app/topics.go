package app

import (
	"maps"
	"reflect"
	"slices"

	"github.com/danielgtaylor/huma/v2"

	"github.com/ingrest-dev/ingrest/internal/api"
	"github.com/ingrest-dev/ingrest/internal/apps"
	"github.com/ingrest-dev/ingrest/internal/containers"
	"github.com/ingrest-dev/ingrest/internal/coreapi"
	"github.com/ingrest-dev/ingrest/internal/jobs"
	"github.com/ingrest-dev/ingrest/internal/metrics"
	"github.com/ingrest-dev/ingrest/internal/realtime"
	"github.com/ingrest-dev/ingrest/internal/shield"
)

type ChangeEvent api.Change

func topicPayloads() map[string]any {
	return map[string]any{
		realtime.TopicChanges:  ChangeEvent{},
		jobs.TopicJobs:         coreapi.JobItem(&jobs.Job{}),
		metrics.TopicMetrics:   metrics.Sample{},
		metrics.TopicProcesses: []metrics.MetricsProcess{},
		containers.TopicStats:  []containers.ContainerStatsItem{},
		containers.TopicEvents: containers.ContainerEvent{},
		shield.TopicEvents:     shield.ShieldEvent{},
		apps.TopicApps:         apps.AppEvent{},
	}
}

func registerTopics(doc *huma.OpenAPI) {
	reg := doc.Components.Schemas
	payloads := topicPayloads()
	schema := &huma.Schema{
		Type:       huma.TypeObject,
		Required:   slices.Sorted(maps.Keys(payloads)),
		Properties: make(map[string]*huma.Schema, len(payloads)),
	}
	for topic, payload := range payloads {
		schema.Properties[topic] = reg.Schema(reflect.TypeOf(payload), true, "")
	}
	reg.Map()["RealtimeTopics"] = schema
	if doc.Extensions == nil {
		doc.Extensions = map[string]any{}
	}
	doc.Extensions["x-realtime-topics"] = map[string]string{"$ref": "#/components/schemas/RealtimeTopics"}
}
