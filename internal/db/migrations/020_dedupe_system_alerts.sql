DELETE FROM system_alerts
WHERE acknowledged = 0
  AND EXISTS (
    SELECT 1 FROM system_alerts s2
    WHERE s2.acknowledged = 0
      AND s2.module = system_alerts.module
      AND s2.code = system_alerts.code
      AND (
        s2.created_at > system_alerts.created_at
        OR (s2.created_at = system_alerts.created_at AND s2.rowid > system_alerts.rowid)
      )
  );
