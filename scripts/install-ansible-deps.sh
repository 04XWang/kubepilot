#!/usr/bin/env bash
set -euo pipefail

# Install control-node dependencies required by the archived Ansible playbooks.
# This script does not modify Kubernetes target nodes.
python3 -m pip install "ansible>=7.0.0,<10.0.0" "netaddr>=0.10.1"
ansible-galaxy collection install ansible.posix community.general community.crypto ansible.utils
