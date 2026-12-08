-- Restore the four destination types. Adding the CHECK fails while an
-- Alertmanager destination exists: delete Alertmanager destinations first.
ALTER TABLE notification_destinations DROP CONSTRAINT notification_destinations_type_check;
ALTER TABLE notification_destinations ADD CONSTRAINT notification_destinations_type_check
    CHECK (type IN ('email', 'webhook', 'slack', 'pagerduty'));
