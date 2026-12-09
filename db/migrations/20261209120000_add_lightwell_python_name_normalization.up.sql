BEGIN;

-- PEP 503 normalization shared by Python package lookups and advisory matching.
CREATE FUNCTION lightwell_normalize_python_name(package_name TEXT)
RETURNS TEXT
LANGUAGE SQL
IMMUTABLE
STRICT
PARALLEL SAFE
AS $$
    SELECT regexp_replace(lower(package_name), '[-_.]+', '-', 'g');
$$;

COMMIT;
