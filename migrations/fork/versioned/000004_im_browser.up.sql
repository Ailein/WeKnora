-- Fork migration: 000004_im_browser
-- Description: Lets an IM channel hand allowlisted senders a member's paired
-- local browser. browser_config holds {enabled, allow_from, owner_user_id}.
DO $$ BEGIN RAISE NOTICE '[Fork migration 000004] Adding IM channel browser_config'; END $$;

ALTER TABLE im_channels
    ADD COLUMN IF NOT EXISTS browser_config JSONB NOT NULL DEFAULT '{}';

DO $$ BEGIN RAISE NOTICE '[Fork migration 000004] IM channel browser_config added'; END $$;
