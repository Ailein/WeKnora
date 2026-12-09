-- Mirrors versioned migration 000141_im_browser:
-- IM channels may hand allowlisted senders a member's local browser.

ALTER TABLE im_channels ADD COLUMN browser_config TEXT NOT NULL DEFAULT '{}';
