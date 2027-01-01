-- Separate revision keeps older clients of /system/settings compatible.
CREATE TABLE preview_settings (
    singleton boolean PRIMARY KEY DEFAULT true CHECK (singleton),
    revision bigint NOT NULL DEFAULT 1 CHECK (revision > 0),
    cache_epoch bigint NOT NULL DEFAULT 0 CHECK (cache_epoch >= 0),
    enabled boolean NOT NULL DEFAULT true,
    width integer NOT NULL DEFAULT 384 CHECK (width BETWEEN 128 AND 768),
    format text NOT NULL DEFAULT 'webp' CHECK (format IN ('webp','png')),
    cad_mode text NOT NULL DEFAULT 'technical' CHECK (cad_mode IN ('technical','realistic')),
    cache_minutes integer NOT NULL DEFAULT 10 CHECK (cache_minutes BETWEEN 1 AND 1440),
    cache_mib integer NOT NULL DEFAULT 32 CHECK (cache_mib BETWEEN 0 AND 256),
    cache_entries integer NOT NULL DEFAULT 128 CHECK (cache_entries BETWEEN 1 AND 1024)
);
INSERT INTO preview_settings DEFAULT VALUES;
