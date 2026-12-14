curl https://openrouter.ai/api/v1/chat/completions \
	-H "Authorization: Bearer $OPENROUTER_API_KEY" \
	-H "Content-Type: application/json" \
	-d '{"model": "deepseek/deepseek-v4.1-flash", "messages": [{"role": "user", "content": "hello"}]}'

