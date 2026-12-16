-- A dispatcher that reads a long range pages through it by ID after its first page (events.Read).
CREATE INDEX event_log_partition_id ON event_log (dispatch_partition, id);
