UPDATE quota_control SET epoch = RANDOM_BYTES(16), status = 'open' WHERE singleton_id = 1;
