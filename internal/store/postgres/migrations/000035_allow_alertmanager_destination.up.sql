-- Allow Alertmanager notification destinations.
ALTER TABLE notification_destinations DROP CONSTRAINT notification_destinations_type_check;
ALTER TABLE notification_destinations ADD CONSTRAINT notification_destinations_type_check
    CHECK (type IN ('email', 'webhook', 'slack', 'pagerduty', 'alertmanager'));
