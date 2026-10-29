-- Migration 055: Drop address_hash column and blocked_addresses table
-- This removes the unused address blacklisting infrastructure that contradicts
-- the platform's zero-address-storage promise. The address_hash column was designed
-- to hold an unsalted SHA-256 hash which can be reversed by brute force.
-- Nothing currently writes these values, and production holds 0 non-null hashes.

-- Drop the blocked_addresses table
DROP TABLE IF EXISTS blocked_addresses;

-- Remove address_hash column from users table
ALTER TABLE users DROP COLUMN IF EXISTS address_hash;
