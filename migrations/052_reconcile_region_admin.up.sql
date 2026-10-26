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

-- Set verification_tier consistently with verification flags:
-- Neither postcard nor vouch: TierUnverified (0)
UPDATE users
SET verification_tier = 0
WHERE postcard_verified = FALSE
AND vouch_verified = FALSE;

-- Postcard only (no read access under vouch-first model): TierUnverified (0)
UPDATE users
SET verification_tier = 0
WHERE postcard_verified = TRUE
AND vouch_verified = FALSE;

-- Vouch only: TierVouched (1)
UPDATE users
SET verification_tier = 1
WHERE postcard_verified = FALSE
AND vouch_verified = TRUE;

-- Both postcard and vouch: TierPostcard (2)
UPDATE users
SET verification_tier = 2
WHERE postcard_verified = TRUE
AND vouch_verified = TRUE;
