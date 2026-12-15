-- The W3C traceparent of the request that wrote the event, when OpenTelemetry export is on.
ALTER TABLE event_log ADD COLUMN trace text;
