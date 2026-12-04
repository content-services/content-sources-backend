#!/bin/bash

# Generates a self-signed CA and broker certificate for the local Kafka broker's SASL_SSL
# listener, so the IT-managed Kafka code path can be exercised without VPN or real credentials.
#
# The broker reads the PKCS12 keystore and its password files from /etc/kafka/secrets (mounted
# from CERT_DIR). The Go client verifies the broker against ca.crt via it_kafka.capath.
#
# The apache/kafka image exits at startup if the advertised listeners mention SSL:// and these
# files are missing, so every make target that starts the broker runs this first.

CERT_DIR="compose_files/kafka/secrets"
mkdir -p "${CERT_DIR}"

CA_KEY="${CERT_DIR}/ca.key"
CA_CRT="${CERT_DIR}/ca.crt"
SERVER_KEY="${CERT_DIR}/server.key"
SERVER_CSR="${CERT_DIR}/server.csr"
SERVER_CRT="${CERT_DIR}/server.crt"
KEYSTORE="${CERT_DIR}/kafka.keystore.p12"
KEYSTORE_CREDS="${CERT_DIR}/keystore_creds"
KEY_CREDS="${CERT_DIR}/key_creds"
PASS="kafka-dev"

if [[ -f "${CA_CRT}" && -f "${KEYSTORE}" && -f "${KEYSTORE_CREDS}" && -f "${KEY_CREDS}" ]]; then
  echo "dev kafka certs exist, skipping"
  exit 0
fi

# A partial or mismatched set is worse than none: if the CA is regenerated but the keystore isn't,
# the client trusts a CA that didn't sign the broker's certificate. Delete all, regenerate all.
rm -rf "${CERT_DIR:?}"/*

# generate CA key and cert with long expiration (10 years)
# Generate the CA's 4096-bit RSA private key
openssl genrsa -out "${CA_KEY}" 4096

# Create a self-signed CA certificate (the root of trust) valid for 10 years
openssl req -new -x509 -days 3650 -key "${CA_KEY}" -out "${CA_CRT}" \
  -subj "/CN=KafkaDevCA"

# generate the broker key and cert.
# The SANs are load-bearing: Sarama turns on hostname verification whenever TLS is enabled and
# derives the server name from the broker address, so the cert must cover the advertised
# "localhost:9094".
# Generate the broker's 4096-bit RSA private key
openssl genrsa -out "${SERVER_KEY}" 4096

# Create a Certificate Signing Request (CSR) for the broker with SANs
openssl req -new -key "${SERVER_KEY}" -out "${SERVER_CSR}" \
  -subj "/CN=localhost" \
  -addext "subjectAltName=DNS:localhost,DNS:kafka,IP:127.0.0.1"

# Sign the broker's CSR with the CA to create the broker certificate (CA vouches for broker)
openssl x509 -req -days 3650 -in "${SERVER_CSR}" \
  -CA "${CA_CRT}" -CAkey "${CA_KEY}" -CAcreateserial \
  -out "${SERVER_CRT}" \
  -extensions v3_req \
  -extfile <(echo -e "[v3_req]\nkeyUsage = digitalSignature, keyEncipherment\nextendedKeyUsage = serverAuth\nsubjectAltName = DNS:localhost,DNS:kafka,IP:127.0.0.1")

# Bundle broker's private key, certificate, and CA chain into a password-protected PKCS12 keystore
openssl pkcs12 -export \
  -inkey "${SERVER_KEY}" -in "${SERVER_CRT}" -certfile "${CA_CRT}" \
  -name kafka -out "${KEYSTORE}" -passout "pass:${PASS}"

printf '%s' "${PASS}" >"${KEYSTORE_CREDS}"
printf '%s' "${PASS}" >"${KEY_CREDS}"

# Under rootless podman the container user maps to a host subuid that isn't ours, so the broker
# can't open its own keystore unless these are world-readable. That includes the private key.
# Don't "fix" this to 600: they're self-signed throwaways on a developer laptop.
chmod 644 "${CERT_DIR}"/*

echo "dev kafka certs generated successfully in ${CERT_DIR}"
