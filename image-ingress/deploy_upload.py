"""Upload the single WSL build and its source archive using SFTP only."""

import os
from pathlib import Path
import sys

import paramiko


def main():
    # Authentication is supplied by the execution environment, never files.
    host, destination = sys.argv[1:3]
    client = paramiko.SSHClient()
    client.load_system_host_keys()
    client.set_missing_host_key_policy(paramiko.AutoAddPolicy())
    kwargs = dict(hostname=host, username="root", timeout=15)
    if host == "192.168.5.1":
        kwargs["key_filename"] = r"C:\114514\program\mcp\kwrt_ed25519"
    else:
        kwargs["password"] = os.environ["INGRESS_DEPLOY_PASSWORD"]
    client.connect(**kwargs)
    try:
        with client.open_sftp() as sftp:
            for name in ("request-image-ingress", "source.tar.gz"):
                local = Path(__file__).parent / name
                remote = destination + "/" + name
                sftp.put(str(local), remote)
                sftp.chmod(remote, 0o755 if name == "request-image-ingress" else 0o600)
                print(f"Uploaded {name}: {local.stat().st_size} bytes")
    finally:
        client.close()


if __name__ == "__main__":
    main()
