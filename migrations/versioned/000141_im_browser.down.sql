-- Rollback: 000141_im_browser
DO $$ BEGIN RAISE NOTICE '[Migration 000141] Dropping IM channel browser_config'; END $$;

ALTER TABLE im_channels
    DROP COLUMN IF EXISTS browser_config;

DO $$ BEGIN RAISE NOTICE '[Migration 000141] IM channel browser_config dropped'; END $$;
