-- name: DeleteStaleVerificationCodes :execrows
DELETE FROM email_verification_codes
WHERE (used_at IS NOT NULL AND used_at < NOW() - INTERVAL '7 days')
   OR (expires_at < NOW() - INTERVAL '1 day');
