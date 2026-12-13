ALTER TABLE model_usage
    MODIFY metric ENUM('chat_tokens', 'embedding_calls', 'rerank_calls') NOT NULL;
