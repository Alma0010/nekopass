#!/usr/bin/python3
"""Native service updates from Alma0010/nekopass GitHub Releases."""
import argparse
import fcntl
import hashlib
import json
import os
import pathlib
import platform
import pwd
import re
import shutil
import subprocess
import sys
import tarfile
import tempfile
import time
import urllib.parse
import urllib.request

REPOSITORY = 'Alma0010/nekopass'
BASE = 'https://github.com/' + REPOSITORY + '/releases/download'
TAG = re.compile(r'^v([0-9]{1,8})\.([0-9]{1,8})\.([0-9]{1,8})$')
SERVICE = re.compile(r'^nekopass(?:-agent(?:-[a-z0-9]{1,16})?|-panel-[a-z0-9]{1,16})?$')


class HTTPSRedirect(urllib.request.HTTPRedirectHandler):
    def redirect_request(self, req, fp, code, msg, headers, newurl):
        if urllib.parse.urlsplit(newurl).scheme != 'https':
            raise ValueError('Download redirect must use HTTPS')
        return super().redirect_request(req, fp, code, msg, headers, newurl)


def download(url, target, limit=120 * 1024 * 1024):
    assert url.startswith('https://')
    if shutil.which('curl'):
        # Match the installer download path: retry transient GitHub/CDN stalls,
        # bound each attempt, and keep redirects restricted to HTTPS.
        run(['curl', '--fail', '--silent', '--show-error', '--location',
             '--proto', '=https', '--proto-redir', '=https', '--http1.1',
             '--connect-timeout', '15', '--max-time', '120', '--retry', '2',
             '--retry-all-errors', '--max-filesize', str(limit),
             '--output', str(target), '--url', url], stderr=subprocess.DEVNULL)
        if not target.is_file() or target.stat().st_size > limit:
            raise ValueError('Download exceeds size limit')
        return
    opener = urllib.request.build_opener(HTTPSRedirect())
    req = urllib.request.Request(url, headers={'User-Agent': 'Nekopass-Updater'})
    started = time.monotonic()
    with opener.open(req, timeout=30) as response, target.open('wb') as output:
        total = 0
        while True:
            chunk = response.read(65536)
            if not chunk:
                break
            total += len(chunk)
            if total > limit or time.monotonic() - started > 300:
                raise ValueError('Download exceeds size or time limit')
            output.write(chunk)


def release_metadata(version):
    if version != 'latest' and not TAG.fullmatch(version):
        raise ValueError('Invalid release tag')
    endpoint = 'latest' if version == 'latest' else 'tags/' + version
    req = urllib.request.Request('https://api.github.com/repos/' + REPOSITORY + '/releases/' + endpoint, headers={'Accept': 'application/vnd.github+json', 'User-Agent': 'Nekopass-Updater'})
    with urllib.request.build_opener(HTTPSRedirect()).open(req, timeout=15) as response:
        data = response.read(1024 * 1024 + 1)
    if len(data) > 1024 * 1024:
        raise ValueError('Invalid release response')
    release = json.loads(data)
    if version != 'latest' and release.get('tag_name') != version:
        raise ValueError('Release tag mismatch')
    if release.get('draft') or release.get('prerelease') or not TAG.fullmatch(release.get('tag_name', '')):
        raise ValueError('No stable release available')
    return release


def verify_asset(path, version, name):
    # Fetch the digest independently of the binary mirror, before running even -version.
    release = release_metadata(version)
    url = BASE + '/' + release['tag_name'] + '/' + name
    matches = [a for a in release['assets'] if a['name'] == name and a['browser_download_url'] == url]
    if len(matches) != 1:
        raise ValueError('Missing or ambiguous release asset')
    digest = hashlib.sha256()
    with path.open('rb') as stream:
        for block in iter(lambda: stream.read(1024 * 1024), b''):
            digest.update(block)
    if matches[0].get('digest') != 'sha256:' + digest.hexdigest():
        raise ValueError('Release SHA-256 mismatch')


def latest():
    release = release_metadata('latest')
    version = release.get('tag_name', '')
    required = {'nekopass-agent-linux-amd64', 'nekopass-agent-linux-arm64', 'nekopass-panel-linux-amd64.tar.gz', 'nekopass-panel-linux-arm64.tar.gz', 'install-agent.sh', 'install-panel.sh'}
    found = {asset['name'] for asset in release.get('assets', []) if asset.get('browser_download_url') == BASE + '/' + version + '/' + asset.get('name', '')}
    if not required.issubset(found):
        raise ValueError('Release files are incomplete')
    return version


def run(args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)


def current(binary, agent):
    output = subprocess.check_output([str(binary), '-version'], text=True, timeout=15).strip().split()
    if len(output) != 3 or output[0] != ('nekopass-agent' if agent else 'nekopass'):
        raise ValueError('Invalid service binary')
    return output[1]


def normalize_download_base(value):
    if not isinstance(value, str) or not value or len(value) > 2048 or any(c.isspace() or ord(c) < 32 or ord(c) == 127 for c in value) or any(c in value for c in '\\?#'):
        raise ValueError('Invalid release download base')
    u = urllib.parse.urlsplit(value)
    if u.scheme != 'https' or not value.startswith('https://') or not u.hostname or u.username is not None or u.password is not None or u.query or u.fragment:
        raise ValueError('Invalid release download base')
    if u.port is not None and not 1 <= u.port <= 65535:
        raise ValueError('Invalid download port')
    return value.rstrip('/')


def read_request(path):
    fd = os.open(path, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
    with os.fdopen(fd, 'rb') as file:
        import stat
        if not stat.S_ISREG(os.fstat(file.fileno()).st_mode):
            raise ValueError('Update request must be a regular file')
        data = file.read(4097)
    if len(data) > 4096:
        raise ValueError('Update request too large')
    request = json.loads(data)
    if not isinstance(request, dict) or set(request) not in ({'generation', 'version'}, {'generation', 'version', 'download_base'}) or type(request['generation']) is not int or not 1 <= request['generation'] <= 2**63-1 or not isinstance(request['version'], str) or not TAG.fullmatch(request['version']):
        raise ValueError('Invalid update request')
    if 'download_base' in request:
        request['download_base'] = normalize_download_base(request['download_base'])
    return request


def write_result(directory, service, request, state, error=''):
    account = service if service.startswith('nekopass-agent') else subprocess.check_output(['systemctl', 'show', service, '-p', 'User', '--value'], text=True).strip()
    owner = pwd.getpwnam(account)
    fd, name = tempfile.mkstemp(prefix='.update-result-', dir=directory)
    try:
        with os.fdopen(fd, 'w') as file:
            json.dump({'generation': request['generation'], 'version': request['version'], 'state': state, 'error': error[:500]}, file)
            file.flush()
            os.fsync(file.fileno())
        os.chown(name, owner.pw_uid, owner.pw_gid)
        os.chmod(name, 0o600)
        os.replace(name, directory / 'update-result.json')
    finally:
        pathlib.Path(name).unlink(missing_ok=True)


def extract_panel(package, stage):
    with tarfile.open(package, 'r:gz') as archive:
        total = 0
        for member in archive.getmembers():
            path = pathlib.PurePosixPath(member.name)
            if path.is_absolute() or '..' in path.parts or not member.isfile() or not (member.name in {'LICENSE', 'bin/nekopass', 'bin/nekopassctl', 'bin/nekopass-update'} or member.name.startswith('web/')):
                raise ValueError('Unexpected panel archive member')
            total += member.size
            if total > 200 * 1024 * 1024:
                raise ValueError('Panel archive too large')
            target = stage.joinpath(*path.parts)
            target.parent.mkdir(parents=True, exist_ok=True)
            # The root update unit uses UMask=0077, but migration runs as the
            # panel user and needs to traverse the staged executable directory.
            for directory in [target.parent, *target.parent.parents]:
                if directory == stage.parent:
                    break
                directory.chmod(0o755)
            with archive.extractfile(member) as source, target.open('wb') as dest:
                shutil.copyfileobj(source, dest)
            target.chmod(0o755 if path.parts[0] == 'bin' else 0o644)


def install_tool(source, target):
    directory = os.open(target.parent, os.O_RDONLY | os.O_DIRECTORY)
    try:
        fcntl.flock(directory, fcntl.LOCK_EX)
        shutil.copy2(source, target)
        target.chmod(0o755)
    finally:
        os.close(directory)


def setup_panel_update(service):
    if service.startswith('nekopass-agent'):
        raise ValueError('Panel service required')
    base = pathlib.Path('/opt/nekopass' if service == 'nekopass' else '/opt/' + service)
    directory = pathlib.Path('/var/lib') / service
    if base.resolve() != base or directory.resolve() != directory:
        raise ValueError('Invalid installation directory')
    run(['systemctl', 'daemon-reload'])
    account = subprocess.check_output(['systemctl', 'show', service, '-p', 'User', '--value'], text=True).strip()
    if not re.fullmatch(r'[a-z_][a-z0-9_-]{0,31}', account):
        raise ValueError('Invalid service user')
    owner = pwd.getpwnam(account)
    directory.mkdir(mode=0o700, exist_ok=True)
    os.chown(directory, owner.pw_uid, owner.pw_gid)
    dropin = pathlib.Path('/etc/systemd/system') / (service + '.service.d')
    dropin.mkdir(mode=0o755, exist_ok=True)
    (dropin / 'update.conf').write_text('[Service]\nStateDirectory=' + service + '\nEnvironment=NEKOPASS_PANEL_UPDATE_DIR=' + str(directory) + '\n')
    updater_unit = pathlib.Path('/etc/systemd/system') / (service + '-update.service')
    updater_unit.write_text(f'''[Unit]
Description=Nekopass panel release updater
After=network-online.target
[Service]
Type=oneshot
ExecStart=/usr/local/bin/nekopassctl {'panel' if service == 'nekopass' else service} update
TimeoutStartSec=600
UMask=0077
NoNewPrivileges=true
PrivateTmp=true
ProtectHome=true
ProtectSystem=strict
ReadWritePaths={base} {directory} /run/lock /etc/systemd/system /usr/local/bin/nekopassctl
''')
    path_unit = pathlib.Path('/etc/systemd/system') / (service + '-update.path')
    path_unit.write_text(f'''[Unit]
Description=Watch Nekopass panel update requests
[Path]
PathExists={directory}/update-request.json
Unit={service}-update.service
[Install]
WantedBy=multi-user.target
''')
    run(['systemctl', 'daemon-reload'])
    run(['systemctl', 'enable', '--now', service + '-update.path'])
    marker = directory / 'panel-update-ready'
    marker.write_text('systemd\n')
    marker.chmod(0o644)


class DownloadSourceError(ValueError):
    pass


def check_agent_download_source(base, download_base):
    if download_base == BASE:
        return
    try:
        config = base / 'bin/nekopass-agent-update-source.json'
        fd = os.open(config, os.O_RDONLY | os.O_NOFOLLOW | os.O_NONBLOCK)
        with os.fdopen(fd, 'rb') as file:
            import stat
            info = os.fstat(file.fileno())
            if not stat.S_ISREG(info.st_mode) or info.st_uid != 0 or info.st_mode & 0o022:
                raise ValueError('Agent update source must be root-owned and protected')
            data = file.read(4097)
        if len(data) > 4096:
            raise ValueError('Agent update source is too large')
        source = json.loads(data)
        if not isinstance(source, dict) or set(source) != {'download_base'} or normalize_download_base(source['download_base']) != download_base:
            raise ValueError('Download source changed; rerun the installer to authorize it')
    except (OSError, ValueError, TypeError, KeyError) as error:
        raise DownloadSourceError('Rerun the installer to authorize the update source') from error

ASSET = re.compile(r'[\w.-]+-[\w-]{8}\.(?:js|css|svg|woff2)')


def referenced_assets(web):
    # A custom file can look like a Vite chunk. Only remove names referenced
    # by the outgoing pages or their dependency graph.
    assets = web / 'assets'
    if assets.is_symlink() or web.resolve() != web:
        return set()
    pending = [p for p in (web / 'pages').glob('*.html') if p.resolve() == p]
    if (web / 'index.html').is_file():
        pending.append(web / 'index.html')
    found = set()
    while pending:
        path = pending.pop()
        if path.is_symlink() or not path.is_file() or path.stat().st_size > 16 * 1024 * 1024:
            continue
        for name in re.findall(r'[\w.-]+-[\w-]{8}\.(?:js|css|svg|woff2)', path.read_text(errors='ignore')):
            if name not in found:
                found.add(name)
                if name.endswith(('.js', '.css')):
                    pending.append(assets / name)
    return found


def prune_assets(web, staged, previous):
    # Only retire generated files after a successful update. Never follow links.
    assets = web / 'assets'
    fresh = staged / 'assets'
    if not fresh.is_dir() or not assets.is_dir() or web.resolve() != web or assets.is_symlink():
        return 0
    keep = {item.name for item in fresh.iterdir() if item.is_file()}
    if not any(ASSET.fullmatch(name) and name.endswith('.js') for name in keep):
        return 0
    removed = 0
    for item in assets.iterdir():
        if item.name not in previous or item.name in keep or not ASSET.fullmatch(item.name) or item.is_symlink() or not item.is_file():
            continue
        stat = item.stat()
        if stat.st_nlink == 1 and stat.st_uid == os.geteuid():
            item.unlink()
            removed += 1
    return removed


def update(service, version, download_base=BASE):
    download_base = normalize_download_base(download_base)
    agent = service.startswith('nekopass-agent')
    base = pathlib.Path('/opt/nekopass' if service in {'nekopass', 'nekopass-agent'} else '/opt/' + service)
    binary = base / 'bin' / ('nekopass-agent' if agent else 'nekopass')
    if base.resolve() != base or binary.is_symlink() or not binary.is_file():
        raise ValueError('Installation directory is invalid')
    if agent:
        check_agent_download_source(base, download_base)
    pending = binary.with_name(binary.name + ".update-pending")
    candidate = binary.with_name(binary.name + ".next")
    resume_active = False
    if not agent and pending.exists():
        recovery = json.loads(pending.read_text())
        required = recovery['version']
        resume_active = recovery['was_active'] is True
        if not TAG.fullmatch(required) or tuple(map(int, TAG.fullmatch(version).groups())) < tuple(map(int, TAG.fullmatch(required).groups())):
            raise ValueError("Incomplete panel migration requires the same or a newer release")
    old = current(binary, agent)
    if not pending.exists() and TAG.fullmatch(old) and tuple(map(int, TAG.fullmatch(old).groups())) >= tuple(map(int, TAG.fullmatch(version).groups())):
        print('Already up to date:', old, flush=True)
        return
    arch = {'x86_64': 'amd64', 'aarch64': 'arm64'}.get(platform.machine())
    if not arch:
        raise ValueError('Only Linux amd64/arm64 is supported')
    active = subprocess.run(['systemctl', 'is-active', '--quiet', service]).returncode == 0 or resume_active
    # Staging stays on the binary filesystem, allowing atomic rename.
    with tempfile.TemporaryDirectory(prefix='.update-', dir=base) as temp:
        stage = pathlib.Path(temp)
        stage.chmod(0o755)
        if agent:
            replacement = stage / 'agent'
            name = 'nekopass-agent-linux-' + arch
            download(download_base + '/' + version + '/' + name, replacement)
            verify_asset(replacement, version, name)
        else:
            package = stage / 'panel.tar.gz'
            name = 'nekopass-panel-linux-' + arch + '.tar.gz'
            download(BASE + '/' + version + '/' + name, package)
            verify_asset(package, version, name)
            extract_panel(package, stage)
            replacement = stage / 'bin/nekopass'
        with replacement.open('rb') as file:
            if file.read(4) != b'\x7fELF':
                raise ValueError('Downloaded file is not a Linux executable')
        replacement.chmod(0o755)
        if current(replacement, agent) != version:
            raise ValueError('Downloaded binary version does not match release')
        previous_assets = set()
        if not agent:
            previous_assets = referenced_assets(base / 'web') - referenced_assets(stage / 'web')
        backup = binary.with_name(binary.name + '.previous')
        if not pending.exists():
            shutil.copy2(binary, backup)
        print('Updating', service, old, '->', version, flush=True)
        if active:
            run(['systemctl', 'stop', service])
        installed = False
        migration_attempted = False
        migration_succeeded = False
        try:
            if not agent:
                config = '/etc/nekopass/control.env' if service == 'nekopass' else '/etc/' + service + '/control.env'
                user = subprocess.check_output(['systemctl', 'show', service, '-p', 'User', '--value'], text=True).strip()
                if not re.fullmatch(r'[a-z_][a-z0-9_-]{0,31}', user):
                    raise ValueError('Invalid service user')
                # Keep the compatible binary and a recovery marker outside temporary
                # staging. A failed migration may also commit some schema steps.
                os.replace(replacement, candidate)
                staged_marker = stage / 'update-pending'
                staged_marker.write_text(json.dumps({'version': version, 'was_active': active}))
                os.replace(staged_marker, pending)
                replacement = candidate
                # Install first: even a power loss immediately after migration
                # must not leave the old executable enabled on the next boot.
                os.replace(replacement, binary)
                installed = True
                migration_attempted = True
                # systemd reads EnvironmentFile directly; no sourcing or credential output.
                run(['systemd-run', '--quiet', '--wait', '--pipe', '--collect', '-p', 'User=' + user, '-p', 'EnvironmentFile=' + config, '--', str(binary), '-mode', 'migrate'])
                migration_succeeded = True
            else:
                os.replace(replacement, binary)
                installed = True
            if not agent:
                # Never perform fallible asset/helper copies before installing
                # the executable compatible with the migrated database.
                shutil.copytree(stage / 'web', base / 'web', dirs_exist_ok=True)
                for name in ['nekopassctl', 'nekopass-update']:
                    source = stage / 'bin' / name
                    if source.is_file():
                        target = pathlib.Path('/usr/local/bin/nekopassctl') if name == 'nekopassctl' else base / 'bin' / name
                        install_tool(source, target)
                run([str(base / 'bin/nekopass-update'), '--service', service, '--setup-panel'])
            if active:
                run(['systemctl', 'start', service])
                time.sleep(3)
                run(['systemctl', 'is-active', '--quiet', service])
        except Exception:
            if agent:
                run(['systemctl', 'stop', service], stdout=subprocess.DEVNULL)
                shutil.copy2(backup, binary)
                if active:
                    run(['systemctl', 'start', service])
            elif active and (installed and migration_succeeded or not migration_attempted and not pending.exists()):
                run(['systemctl', 'start', service])
            raise
        if not agent:
            pending.unlink(missing_ok=True)
            try:
                prune_assets(base / 'web', stage / 'web', previous_assets)
            except OSError as error:
                print('Old frontend cleanup skipped:', type(error).__name__, file=sys.stderr)
        print('Update complete:', version, flush=True)


def main():
    p = argparse.ArgumentParser(description=__doc__)
    p.add_argument('--service')
    p.add_argument('--capabilities', action='store_true', help=argparse.SUPPRESS)
    p.add_argument('--version', default='latest')
    p.add_argument('--check', action='store_true')
    p.add_argument('--request', action='store_true')
    p.add_argument('--setup-panel', action='store_true', help=argparse.SUPPRESS)
    p.add_argument('--verify-asset', nargs=3, metavar=('PATH', 'TAG', 'NAME'), help=argparse.SUPPRESS)
    args = p.parse_args()
    if args.verify_asset:
        path, version, name = args.verify_asset
        try:
            verify_asset(pathlib.Path(path), version, name)
        except (OSError, KeyError, TypeError, ValueError) as error:
            print('Cannot verify GitHub release digest:', type(error).__name__, file=sys.stderr)
            return 1
        return 0
    if args.capabilities:
        print(json.dumps({'download_base': True, 'verify_digest': True}))
        return 0
    if not SERVICE.fullmatch(args.service or '') or os.geteuid() != 0:
        p.error('Run as root with a valid Nekopass service')
    if args.setup_panel:
        setup_panel_update(args.service)
        return 0
    lock = pathlib.Path('/run/lock') / (args.service + '-update.lock')
    with lock.open('w') as locked:
        fcntl.flock(locked, fcntl.LOCK_EX)
        directory = pathlib.Path('/var/lib') / args.service
        request = None
        try:
            # Repair the integration under the uninstall lock. A queued update
            # must not recreate the units of a panel removed while it waited.
            if not args.service.startswith('nekopass-agent') and not args.check and not args.request:
                binary = pathlib.Path('/opt') / args.service / 'bin/nekopass'
                if not binary.is_file():
                    raise ValueError('Panel is no longer installed')
                setup_panel_update(args.service)
            if args.request:
                if directory.resolve() != directory:
                    raise ValueError('Invalid update state directory')
                name = directory / 'update-request.json'
                if not name.exists():
                    return
                request = read_request(name)
                if 'download_base' in request and not args.service.startswith('nekopass-agent'):
                    raise ValueError('Custom download sources require an Agent service')
                name.unlink()
                write_result(directory, args.service, request, 'running')
                version = request['version']
            else:
                version = latest() if args.version == 'latest' else args.version
            if not TAG.fullmatch(version):
                raise ValueError('Invalid release version')
            if args.check:
                agent = args.service.startswith('nekopass-agent')
                base = '/opt/nekopass' if args.service in {'nekopass', 'nekopass-agent'} else '/opt/' + args.service
                installed = current(pathlib.Path(base) / 'bin' / ('nekopass-agent' if agent else 'nekopass'), agent)
                print('Current:', installed, '\nLatest:', version, '\nRelease: https://github.com/' + REPOSITORY + '/releases/tag/' + version)
                return
            if request and 'download_base' in request:
                update(args.service, version, request['download_base'])
            else:
                update(args.service, version)
            if request:
                write_result(directory, args.service, request, 'completed')
        except Exception as error:
            # Never echo response bodies, EnvironmentFile or credentials.
            print('Update failed:', type(error).__name__, '; inspect the service log and network connection.', file=sys.stderr)
            if request:
                detail = '更新下载源尚未确认，请重新执行面板生成的节点安装命令' if isinstance(error, DownloadSourceError) else '更新失败，请查看更新服务日志和网络连接'
                write_result(directory, args.service, request, 'failed', detail)
            return 1
    return 0


if __name__ == '__main__':
    sys.exit(main())
