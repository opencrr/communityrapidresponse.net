# Lock order

Every transaction that takes more than one of these locks takes them in this
order. Within one step, it locks rows in ascending ID order.

1. `groups`
2. `connections`
3. connection action parents (`connection_actions`, a later table)
4. group proposals (`group_proposals`, a later table)
5. fingerprint locks (`fingerprint_locks`, a later table)
6. `users`
7. `user_encryption_keys`
8. `verification_requests`
9. `geographic_regions`
10. `user_regions`
11. group members, group bans (`group_blocked_users`), invite links and invitations
12. secrets, secret versions and wrapped-key rows

## Rules

- Look up the IDs you need before the transaction. The transaction's first
  statement takes the first lock.
- Every check after a lock is a locking read. Recheck the looked-up IDs, and
  retry the transaction if they changed.
- **`users` rows.** Lock up front, with `LockUsersTx`, every `users` row the
  transaction will change, read with a locking read, or reference through a
  foreign key. That includes the actor of an `audit_log` row and the recipient
  of an `email_notifications` row. Inserting a row with a foreign key takes a
  shared lock on the referenced row.
- **Cross-group rows.** A transaction that holds only connection-action and
  proposal locks never inserts a row with a foreign key to another group's
  `groups` row.
- **Retry.** Use `TransactionWithRetry` only for functions with no outside effects.

## Helpers

`LockGroupsTx`, `LockConnectionsTx` and `LockUsersTx` in
`internal/database/governance.go` de-duplicate, sort and lock the IDs.
`EligibleAdminsTx` documents which locks the caller must already hold.

## Status

Code written before this document does not all follow it yet. The governance
tasks bring each path into line as they rebuild it. New code follows it.
