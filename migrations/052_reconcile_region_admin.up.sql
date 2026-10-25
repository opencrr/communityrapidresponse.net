-- Migration 052: Clear admin rights for users who don't have both postcard and vouch verification
-- This ensures that admin access requires BOTH postcard AND vouch verification

-- Clear is_admin for users who are not both postcard and vouch verified
UPDATE user_regions ur
SET is_admin = FALSE
WHERE EXISTS (
    SELECT 1 FROM users u
    WHERE u.id = ur.user_id
    AND (u.postcard_verified = FALSE OR u.vouch_verified = FALSE)
);

-- Reset verification_tier for postcard-only users to TierUnverified (0)
-- since vouch-first model means postcard-only users have no read access
UPDATE users
SET verification_tier = 0
WHERE postcard_verified = TRUE
AND vouch_verified = FALSE;

-- Reset verification_tier for unverified users (ensure consistency)
UPDATE users
SET verification_tier = 0
WHERE postcard_verified = FALSE
AND vouch_verified = FALSE;
