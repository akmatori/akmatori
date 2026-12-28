# Same base image as the init container of the Akmatori stack.
FROM alpine:3.19
RUN apk add --no-cache curl jq openssh-client-default openssh-keygen
COPY setup.sh /setup.sh
ENTRYPOINT ["/setup.sh"]
