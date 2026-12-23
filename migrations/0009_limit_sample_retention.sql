-- ULT-09c: the brain's retention sweep deletes limit samples older than a
-- year (03 §3). DELETE on this table only: no other table loses rows.
GRANT DELETE ON limit_sample TO ultron_app;
