# The demo's agent image: no model, no credential, no network. It runs a stand-in TUI under
# `egzo agent run`, so the agent reports its status and the hub's terminal works as for any agent.
FROM docker.io/library/alpine:3
RUN apk add --no-cache curl python3 git
COPY egzo /usr/local/bin/egzo
COPY demo-tui /usr/local/bin/demo-tui
RUN chmod +x /usr/local/bin/demo-tui
ENTRYPOINT ["/usr/local/bin/egzo", "agent", "run", "--"]
CMD ["/usr/local/bin/demo-tui"]
