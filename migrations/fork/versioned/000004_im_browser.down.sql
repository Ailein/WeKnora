-- Rollback: fork 000004_im_browser
DO $$ BEGIN RAISE NOTICE '[Fork migration 000004] Dropping IM channel browser_config'; END $$;

ALTER TABLE im_channels
    DROP COLUMN IF EXISTS browser_config;

DO $$ BEGIN RAISE NOTICE '[Fork migration 000004] IM channel browser_config dropped'; END $$;
