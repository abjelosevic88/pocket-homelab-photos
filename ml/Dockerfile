# Pocket Photos ML add-on (the "ml" compose profile): smart search, faces and
# text in photos for the Pocket library. See ml/server.py and docs/ml.md.
FROM python:3.12-slim-bookworm
ENV PYTHONDONTWRITEBYTECODE=1 PYTHONUNBUFFERED=1 PIP_NO_CACHE_DIR=1 PIP_DISABLE_PIP_VERSION_CHECK=1
COPY requirements.txt /app/requirements.txt
RUN pip install -r /app/requirements.txt \
 && pip install --no-deps rapidocr-onnxruntime==1.2.3 \
 && groupadd -g 1000 app && useradd -u 1000 -g app -d /cache -M app \
 && mkdir -p /cache && chown app:app /cache
COPY server.py /app/server.py
ENV ML_CACHE=/cache ML_PORT=3003
VOLUME ["/cache"]
EXPOSE 3003
USER app
HEALTHCHECK --interval=30s --timeout=5s --start-period=60s --retries=3 \
  CMD python -c "import urllib.request,sys; sys.exit(0 if urllib.request.urlopen('http://127.0.0.1:3003/health', timeout=4).status == 200 else 1)"
LABEL org.opencontainers.image.title="Pocket Photos ML" \
      org.opencontainers.image.description="Smart search, faces and text in photos for Pocket Photos' own library." \
      org.opencontainers.image.source="https://github.com/abjelosevic88/pocket-homelab-photos" \
      org.opencontainers.image.licenses="MIT"
ENTRYPOINT ["python", "/app/server.py"]
