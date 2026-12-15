"""Exercise the bundled panel installer and uninstaller on Linux as root.

The fixture uses its own PostgreSQL database and role and allocates free HTTP
and gRPC ports. It removes the temporary service and accounts after the test.
"""
import hashlib
import argparse
import functools
import http.cookiejar
import http.server
import json
import os
import pathlib
import pty
import re
import shutil
import socket
import ssl
import stat
import subprocess
import sys
import tempfile
import threading
import time
import urllib.error
import urllib.request

SERVICE = 'nekopass-panel-freshfix'
DIRECTORIES = [pathlib.Path('/opt') / SERVICE, pathlib.Path('/etc') / SERVICE,
               pathlib.Path('/var/lib') / SERVICE,
               pathlib.Path('/etc/systemd/system') / (SERVICE + '.service.d')]
UNITS = [SERVICE + '.service', SERVICE + '-update.service', SERVICE + '-update.path']
AGENT_SERVICES = ('nekopass-agent-removal1', 'nekopass-agent-removal2')
AGENT_UNIT_SUFFIXES = ('-uninstall.path', '-uninstall.service', '-update.path', '-update.service', '.service')


def run(args, **kwargs):
    return subprocess.run(args, check=True, **kwargs)


def diagnostic(label, output, secrets=()):
    for secret in secrets:
        if secret:
            output = output.replace(secret, '[redacted]')
    output = re.sub(r'(?mi)^.*(?:password|token|authorization|密码|密钥)\s*[:=：].*$', '[credential line redacted]', output)
    output = re.sub(r'\b[a-fA-F0-9]{40,}\b', '[redacted]', output)
    if output.strip():
        print(label, file=sys.stderr, flush=True)
        for line in output[-3000:].splitlines()[-25:]:
            print('  ' + ''.join(char if char.isprintable() else '?' for char in line), file=sys.stderr, flush=True)


def native_step(label, args, *, secrets=(), **kwargs):
    result = subprocess.run(args, capture_output=True, encoding='utf-8', errors='replace', **kwargs)
    if result.returncode:
        diagnostic(label + ' stdout', result.stdout, secrets)
        diagnostic(label + ' stderr', result.stderr, secrets)
        raise RuntimeError(f'{label} failed (exit {result.returncode})')
    return result


def unit_diagnostics(units, secrets=(), *, journal=False):
    properties = ('LoadState,ActiveState,SubState,FragmentPath,ExecStart,EnvironmentFiles,User,DropInPaths,'
                  'Paths,Unit,NeedDaemonReload,Result,ExecMainCode,ExecMainStatus')
    for unit in units:
        try:
            result = subprocess.run(['systemctl', 'show', '--all', '--no-pager', '-p', properties, unit],
                                    capture_output=True, text=True, errors='replace', timeout=5)
            diagnostic(unit, result.stdout + result.stderr, secrets)
            if journal:
                result = subprocess.run(['journalctl', '-u', unit, '--no-pager', '-n', '20', '-o', 'cat'],
                                        capture_output=True, text=True, errors='replace', timeout=5)
                diagnostic(unit + ' journal', result.stdout + result.stderr, secrets)
        except (OSError, subprocess.TimeoutExpired):
            print(f'Could not read diagnostics for {unit}', file=sys.stderr, flush=True)


def free_port():
    with socket.socket() as sock:
        sock.bind(('0.0.0.0', 0))
        return sock.getsockname()[1]


def sql(port, command, database='postgres'):
    return subprocess.check_output(['runuser', '-u', 'postgres', '--', 'psql',
                                    '-p', str(port), '-XAtq', '-v', 'ON_ERROR_STOP=1',
                                    '-d', database, '-c', command], cwd='/', text=True).strip()


def agent_paths(service):
    base = 'nekopass' if service == 'nekopass-agent' else service
    return [pathlib.Path('/etc') / base, pathlib.Path('/opt') / base, pathlib.Path('/var/lib') / service]


def agent_units(service):
    return [pathlib.Path('/etc/systemd/system') / (service + suffix) for suffix in AGENT_UNIT_SUFFIXES]


def update_lock(service):
    return pathlib.Path('/run/lock') / (service + '-update.lock')


def clean_agent_fixture(services):
    for service in services:
        for unit in agent_units(service):
            subprocess.run(['systemctl', 'stop', unit.name], capture_output=True)
            subprocess.run(['systemctl', 'disable', unit.name], capture_output=True)
            assert unit.resolve() == unit
            unit.unlink(missing_ok=True)
        for directory in agent_paths(service):
            assert directory.resolve() == directory and directory.name in (service, 'nekopass')
            if directory.exists():
                shutil.rmtree(directory)
        update_lock(service).unlink(missing_ok=True)
        subprocess.run(['userdel', service], capture_output=True)
        subprocess.run(['groupdel', service], capture_output=True)
    run(['systemctl', 'daemon-reload'])


def clean_manager_host(cli):
    if cli.exists() or any(path for parent in ('/etc', '/opt', '/var/lib')
                           for path in pathlib.Path(parent).glob('nekopass*')):
        return False
    for action in ('list-units', 'list-unit-files'):
        command = ['systemctl', action, '--no-legend', '--no-pager', 'nekopass*.service', 'nekopass*.path']
        if action == 'list-units':
            command.insert(2, '--all')
        listing = subprocess.run(command, capture_output=True, timeout=10)
        if listing.returncode or listing.stdout.strip():
            return False
    return True


def assert_agent_removed(service):
    for path in agent_paths(service) + agent_units(service):
        assert not path.exists(), path
    assert subprocess.run(['id', '-u', service], capture_output=True).returncode != 0
    assert subprocess.run(['systemctl', 'is-active', '--quiet', service]).returncode != 0


def test_agent_uninstall(api, agent_installer, agent_binary, grpc_port, temporary,
                         cli, isolated_host, remove_panel):
    class QuietHandler(http.server.SimpleHTTPRequestHandler):
        def log_message(self, *_):
            pass

    services = (AGENT_SERVICES[0], 'nekopass-agent') if isolated_host else AGENT_SERVICES
    for service in services:
        for path in agent_paths(service) + agent_units(service) + [update_lock(service)]:
            assert path.resolve() == path and not path.exists()
        assert subprocess.run(['id', '-u', service], capture_output=True).returncode != 0
        assert subprocess.run(['getent', 'group', service], capture_output=True).returncode != 0

    fixture = pathlib.Path(temporary) / 'agent-download'
    fixture.mkdir(mode=0o700)
    shutil.copyfile(agent_binary, fixture / agent_binary.name)
    key, cert = pathlib.Path(temporary) / 'agent-download.key', pathlib.Path(temporary) / 'agent-download.crt'
    run(['openssl', 'req', '-x509', '-newkey', 'rsa:2048', '-nodes', '-days', '1', '-sha256',
         '-subj', '/CN=127.0.0.1', '-addext', 'subjectAltName=IP:127.0.0.1',
         '-keyout', str(key), '-out', str(cert)], capture_output=True)
    handler = functools.partial(QuietHandler, directory=str(fixture))
    context = ssl.SSLContext(ssl.PROTOCOL_TLS_SERVER)
    context.load_cert_chain(cert, key)

    def read_nodes():
        return {node['id']: node for node in api('/api/v1/admin/nodes')}

    def wait_for(check, message):
        deadline = time.monotonic() + 60
        while not check():
            if time.monotonic() >= deadline:
                raise RuntimeError(message)
            time.sleep(.25)

    with http.server.ThreadingHTTPServer(('127.0.0.1', 0), handler) as server:
        server.socket = context.wrap_socket(server.socket, server_side=True)
        thread = threading.Thread(target=server.serve_forever, daemon=True)
        thread.start()
        agent_tokens = []
        try:
            installed_nodes = []
            for i, service in enumerate(services):
                node = api('/api/v1/admin/nodes', {'name': service, 'enabled': i != 0,
                                                  'udp_idle_timeout_seconds': 30}, 'POST')
                installed_nodes.append(node['id'])
                agent_tokens.append(node['token'])
                url = 'https://127.0.0.1:' + str(server.server_port) + '/' + agent_binary.name
                with tempfile.NamedTemporaryFile(dir=temporary) as token_file:
                    token_file.write(node['token'].encode())
                    token_file.flush()
                    native_step(f'Native Agent install for {service}', ['bash', str(agent_installer), '--service-name', service,
                        '--server', 'http://127.0.0.1:' + str(grpc_port), '--token-file', token_file.name,
                        '--binary-url', url, '--sha256', hashlib.sha256(agent_binary.read_bytes()).hexdigest(), '--version', agent_binary.parent.name], secrets=agent_tokens,
                        env={**os.environ, 'CURL_CA_BUNDLE': str(cert)}, timeout=180)

            def agents_ready():
                nodes = read_nodes()
                return all(nodes[node]['online'] and nodes[node]['uninstall_supported'] and
                           nodes[node]['applied_revision'] >= nodes[node]['config_revision']
                           for node in installed_nodes)

            wait_for(agents_ready, 'Native agents did not advertise automatic uninstall or finish syncing')
            target, sibling = services
            target_node, sibling_node = installed_nodes
            sibling_pid = subprocess.check_output(['systemctl', 'show', sibling, '-p', 'MainPID', '--value'])
            assert sibling_pid.strip() not in (b'', b'0')
            sibling_config = (agent_paths(sibling)[0] / 'agent.env').read_bytes()
            shared_cli = cli.read_bytes()
            result = api('/api/v1/admin/nodes/' + str(target_node), method='DELETE')
            assert result['uninstall_state'] == 'queued'

            def uninstall_confirmed():
                node = read_nodes().get(target_node)
                if node and (node['uninstall_status'] or {}).get('state') == 'failed':
                    raise RuntimeError('Native Agent reported an uninstall failure')
                return node is None

            wait_for(uninstall_confirmed, 'Panel did not receive Native Agent uninstall confirmation')
            assert_agent_removed(target)
            assert cli.read_bytes() == shared_cli
            assert read_nodes()[sibling_node]['online'] and api('/healthz')['status'] == 'ok'

            remove_panel()
            assert cli.read_bytes() == shared_cli
            for unit in (sibling, sibling + '-uninstall.path'):
                run(['systemctl', 'is-active', '--quiet', unit])
            assert subprocess.check_output(['systemctl', 'show', sibling, '-p', 'MainPID', '--value']) == sibling_pid
            assert (agent_paths(sibling)[0] / 'agent.env').read_bytes() == sibling_config

            remaining_helper = agent_paths(sibling)[1] / 'bin/nekopass-agent-uninstall'
            native_step('Native removal of the remaining Agent', [str(remaining_helper), '--service-name', sibling],
                        secrets=agent_tokens, timeout=60)
            assert_agent_removed(sibling)
            if isolated_host:
                assert not cli.exists(), 'Packaged manager remained after removing the final installation'
            print('PASS native shared manager retention, panel and Agent uninstall, final cleanup')
        except Exception:
            units = [service + suffix for service in services
                     for suffix in ('.service', '-uninstall.path', '-uninstall.service')]
            unit_diagnostics(units, agent_tokens, journal=True)
            raise
        finally:
            server.shutdown()
            thread.join()
            clean_agent_fixture(services)


def main():
    parser = argparse.ArgumentParser()
    parser.add_argument('--installer', type=pathlib.Path, required=True)
    parser.add_argument('--package', type=pathlib.Path, required=True)
    parser.add_argument('--agent-installer', type=pathlib.Path)
    parser.add_argument('--agent-binary', type=pathlib.Path)
    args = parser.parse_args()
    if bool(args.agent_installer) != bool(args.agent_binary):
        parser.error('--agent-installer and --agent-binary must be supplied together')
    if os.geteuid() != 0 or not pathlib.Path('/run/systemd/system').is_dir():
        raise RuntimeError('Native systemd and root required')
    for directory in [*DIRECTORIES, update_lock(SERVICE)]:
        assert directory.resolve() == directory and not directory.exists()
    for unit in UNITS:
        assert not (pathlib.Path('/etc/systemd/system') / unit).exists()
    assert subprocess.run(['id', '-u', SERVICE], capture_output=True).returncode != 0
    clusters = subprocess.check_output(['pg_lsclusters', '--no-header'], text=True).splitlines()
    version, _, db_port, *_ = next(line.split() for line in clusters if line.split()[3] == 'online')
    assert int(version) >= 14
    assert sql(db_port, "SELECT count(*) FROM pg_database WHERE datname='" + SERVICE + "'") == '0'
    assert sql(db_port, "SELECT count(*) FROM pg_roles WHERE rolname='" + SERVICE + "'") == '0'
    http_port, grpc_port = free_port(), free_port()
    while grpc_port == http_port:
        grpc_port = free_port()
    cli = pathlib.Path('/usr/local/bin/nekopassctl')
    assert not cli.is_symlink()
    isolated_host = clean_manager_host(cli)
    live_pid = subprocess.check_output(['systemctl', 'show', 'nekopass.service', '-p', 'MainPID', '--value'])
    with tempfile.TemporaryDirectory(prefix='nekopass-panel-fresh-e2e-', dir='/var/tmp') as temporary:
        backup = pathlib.Path(temporary) / 'original-cli'
        original_stat = cli.stat() if cli.exists() else None
        if original_stat:
            shutil.copy2(cli, backup)
        test_passwords = []
        try:
            install_args = ['bash', str(args.installer.resolve()), '--package', str(args.package.resolve()),
                                     '--service-name', SERVICE, '--host', '127.0.0.1',
                                     '--http-port', str(http_port), '--grpc-port', str(grpc_port),
                                     '--postgres-version', version, '--db-port', db_port,
                                     '--admin', 'fixture-admin', '--agent-tls', 'plain',
                                     '--firewall', 'skip', '--skip-dependencies', '--yes']
            result = native_step('Fresh native panel install', install_args, cwd='/root', timeout=180)
            assert 'could not change directory' not in result.stderr
            password = re.search(r'管理员密码：([^\r\n]+)', result.stdout)
            assert password and len(password[1]) == 32
            test_passwords.append(password[1])
            assert result.stdout.count('管理员账号：fixture-admin') == 1
            for unit in [SERVICE, SERVICE + '-update.path']:
                run(['systemctl', 'is-active', '--quiet', unit])
                assert subprocess.check_output(['systemctl', 'is-enabled', unit], text=True).strip() == 'enabled'
            opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
            base = 'http://127.0.0.1:' + str(http_port)

            def api(path, data=None, method=None):
                request = urllib.request.Request(base + path,
                    data=json.dumps(data).encode() if data is not None else None,
                    headers={'Content-Type': 'application/json'}, method=method)
                with opener.open(request, timeout=5) as response:
                    return json.load(response)

            assert api('/healthz')['status'] == 'ok'
            api('/api/v1/login', {'username': 'fixture-admin', 'password': password[1]})
            assert api('/api/v1/me')['is_admin'] is True
            assert sql(db_port, 'SELECT count(*) FROM users WHERE is_admin', SERVICE) == '1'
            settings = api('/api/v1/admin/settings')['settings']
            assert settings['captcha_mode'] == 'image' and settings['referral_mode'] == 'first'
            assert settings['referral_rate'] == '15' and settings['smtp']['port'] == 587
            assert settings['registration_email_verification'] is True
            assert '127.0.0.0/8' in settings['target_deny_cidrs']
            assert settings['agent_transport'] == 'plain' and settings['agent_port'] == grpc_port
            assert settings['panel_url'] == base
            with opener.open(base + '/admin/settings', timeout=5) as response:
                assert response.status == 200 and b'<html' in response.read().lower()
            config_file = pathlib.Path('/etc') / SERVICE / 'control.env'
            original_env = config_file.read_bytes()
            blocked = subprocess.run(install_args, cwd='/root', capture_output=True, text=True, timeout=180)
            assert blocked.returncode != 0 and '此服务已有配置' in blocked.stderr
            assert config_file.read_bytes() == original_env
            # Env alone decides whether this is an installed panel. Existing
            # binary/unit/database must allow retry, without losing the admin.
            settings['captcha_mode'] = 'off'
            settings['referral_mode'] = 'recurring'
            settings['referral_rate'] = '12.5'
            api('/api/v1/admin/settings', settings, 'PUT')
            assert config_file.resolve() == pathlib.Path('/etc') / SERVICE / 'control.env'
            config_file.unlink()
            retried = subprocess.run(install_args, cwd='/root', capture_output=True, text=True, timeout=180)
            if retried.returncode:
                diagnostic = args.installer.resolve().parent / 'reinstall-failure.log'
                diagnostic.write_text(retried.stdout + retried.stderr)
                diagnostic.chmod(0o600)
                raise RuntimeError('Native reinstall with missing env failed (exit ' + str(retried.returncode) + ')')
            assert '复用已有数据库' in retried.stdout and '已有管理员账号及密码已保留' in retried.stdout
            assert '管理员账号：' not in retried.stdout
            assert '管理员密码：' not in retried.stdout and config_file.read_bytes() == original_env
            api('/api/v1/login', {'username': 'fixture-admin', 'password': password[1]})
            retained = api('/api/v1/admin/settings')['settings']
            assert retained['captcha_mode'] == 'off' and retained['referral_mode'] == 'recurring'
            assert retained['referral_rate'] == '12.5'
            # Reset is explicit. Dry run and invalid input must leave it intact.
            planned = subprocess.run(install_args + ['--reinstall', '--dry-run'], capture_output=True, text=True, timeout=30)
            assert planned.returncode == 0 and config_file.read_bytes() == original_env
            assert api('/api/v1/admin/settings')['settings']['referral_rate'] == '12.5'
            invalid = subprocess.run(install_args + ['--reinstall', '--agent-installer', 'http://invalid.example.test/script'], capture_output=True, text=True, timeout=180)
            assert invalid.returncode != 0 and config_file.read_bytes() == original_env
            assert api('/api/v1/admin/settings')['settings']['referral_rate'] == '12.5'
            # Rejecting the destructive confirmation leaves the active panel intact.
            master, slave = pty.openpty()
            try:
                os.write(master, b'\n' * 11 + b'cancel\n')
                canceled = subprocess.run([v for v in install_args if v != '--yes'] + ['--reinstall'],
                                          stdin=slave, cwd='/root', capture_output=True, text=True, timeout=180)
            finally:
                os.close(slave)
                os.close(master)
            assert canceled.returncode != 0 and '已取消清空重装' in canceled.stderr
            assert config_file.read_bytes() == original_env
            assert api('/api/v1/admin/settings')['settings']['referral_rate'] == '12.5'
            agent_config = config_file.parent / 'agent.env'
            agent_config.write_text('NEKOPASS_SERVER=http://127.0.0.1:1\n')
            reset = native_step('Explicit panel database reset', install_args + ['--reinstall'],
                                secrets=test_passwords, cwd='/root', timeout=180)
            replacement_password = re.search(r'管理员密码：([^\r\n]+)', reset.stdout)
            assert replacement_password and replacement_password[1] != password[1]
            test_passwords.append(replacement_password[1])
            opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
            api('/api/v1/login', {'username': 'fixture-admin', 'password': replacement_password[1]})
            clean = api('/api/v1/admin/settings')['settings']
            assert clean['captcha_mode'] == 'image' and clean['referral_mode'] == 'first' and clean['referral_rate'] == '15'
            assert agent_config.read_text() == 'NEKOPASS_SERVER=http://127.0.0.1:1\n'
            assert sql(db_port, 'SELECT count(*) FROM users', SERVICE) == '1'
            assert sql(db_port, 'SELECT count(*) FROM nodes', SERVICE) == '0'
            run(['systemctl', 'restart', SERVICE])
            deadline = time.monotonic() + 10
            while True:
                try:
                    assert api('/healthz')['status'] == 'ok'
                    break
                except urllib.error.URLError:
                    if time.monotonic() >= deadline:
                        raise RuntimeError('Fresh panel did not return after restart')
                    time.sleep(.1)
            assert api('/api/v1/me')['is_admin'] is True

            # Uninstall must keep the database, TLS files, and files shared with a local Agent.
            clean['referral_rate'] = '12.5'
            api('/api/v1/admin/settings', clean, 'PUT')
            panel_base, _, panel_state, panel_dropins = DIRECTORIES
            panel_bin = panel_base / 'bin'
            tls_dir = config_file.parent / 'tls'
            tls_dir.mkdir(mode=0o750, exist_ok=True)
            agent_artifacts = {
                panel_bin / 'nekopass-agent': b'fixture Agent executable\n',
                panel_bin / 'nekopass-agent-update-source.json': b'{}\n',
                panel_state / 'state.db': b'fixture Agent state\n',
                agent_config: agent_config.read_bytes(),
            }
            panel_data = {
                tls_dir / 'server.crt': b'fixture TLS certificate\n',
                panel_state / 'runtime.fixture': b'fixture retained panel data\n',
            }
            retained_files = {**agent_artifacts, **panel_data}
            for path, contents in retained_files.items():
                path.write_bytes(contents)
            shared_updater = (panel_bin / 'nekopass-update').read_bytes()
            shared_cli = cli.read_bytes()
            manager_copy = pathlib.Path(temporary) / 'nekopassctl'
            shutil.copy2(cli, manager_copy)
            installed_config = config_file.read_bytes()
            admin_query = "SELECT id, md5(password_hash), is_admin FROM users WHERE username='fixture-admin'"
            retained_admin = sql(db_port, admin_query, SERVICE)
            assert retained_admin.endswith('|t')
            owner_query = "SELECT pg_get_userbyid(datdba) FROM pg_database WHERE datname='" + SERVICE + "'"
            assert sql(db_port, owner_query) == SERVICE
            service_uid = subprocess.check_output(['id', '-u', SERVICE], text=True)
            archive_pattern = '.uninstalled-*/control.env'
            uninstall_args = [str(cli), SERVICE, 'uninstall']

            native_step('Panel uninstall preview', uninstall_args + ['--dry-run'], secrets=test_passwords, timeout=30)
            assert not list(config_file.parent.glob(archive_pattern))
            assert config_file.read_bytes() == installed_config
            run(['systemctl', 'is-active', '--quiet', SERVICE + '-update.path'])
            assert api('/api/v1/admin/settings')['settings']['referral_rate'] == '12.5'

            native_step('Panel uninstall', uninstall_args + ['--yes'], secrets=test_passwords, timeout=60)
            for unit in UNITS:
                assert not (pathlib.Path('/etc/systemd/system') / unit).exists()
                assert subprocess.run(['systemctl', 'is-active', '--quiet', unit]).returncode != 0
                assert subprocess.run(['systemctl', 'is-enabled', '--quiet', unit]).returncode != 0
            for path in (config_file, panel_bin / 'nekopass', panel_base / 'web', panel_dropins):
                assert not path.exists()
            archives = list(config_file.parent.glob(archive_pattern))
            assert len(archives) == 1
            archive = archives[0]
            assert archive.read_bytes() == installed_config
            assert stat.S_IMODE(archive.stat().st_mode) == 0o600
            assert stat.S_IMODE(archive.parent.stat().st_mode) == 0o700
            for path, contents in retained_files.items():
                assert path.read_bytes() == contents
            assert (panel_bin / 'nekopass-update').read_bytes() == shared_updater
            assert cli.read_bytes() == shared_cli
            assert sql(db_port, owner_query) == SERVICE
            assert sql(db_port, admin_query, SERVICE) == retained_admin
            assert subprocess.check_output(['id', '-u', SERVICE], text=True) == service_uid

            # Simulate an empty systemd drop-in directory left by an older uninstaller.
            panel_dropins.mkdir()
            native_step('Repeated panel uninstall', [str(manager_copy), SERVICE, 'uninstall', '--yes'],
                        secrets=test_passwords, timeout=30)
            assert not panel_dropins.exists()
            assert list(config_file.parent.glob(archive_pattern)) == archives

            # A normal install brings the panel back using the existing DB and credentials.
            restored = native_step('Panel reinstall using preserved database', install_args,
                                   secrets=test_passwords, cwd='/root', timeout=180)
            assert '管理员密码：' not in restored.stdout
            opener = urllib.request.build_opener(urllib.request.HTTPCookieProcessor(http.cookiejar.CookieJar()))
            api('/api/v1/login', {'username': 'fixture-admin', 'password': replacement_password[1]})
            assert api('/api/v1/me')['is_admin'] is True
            assert api('/api/v1/admin/settings')['settings']['referral_rate'] == '12.5'
            assert sql(db_port, 'SELECT count(*) FROM users', SERVICE) == '1'
            assert sql(db_port, admin_query, SERVICE) == retained_admin
            assert archive.read_bytes() == installed_config

            # Remove synthetic co-hosted Agent files before exercising a real separate Agent.
            for path in agent_artifacts:
                path.unlink()

            def remove_panel():
                config_before_removal = config_file.read_bytes()
                native_step('Panel uninstall with no shared install directory', uninstall_args + ['--yes'],
                            secrets=test_passwords, timeout=60)
                for path in (panel_base, panel_bin, panel_dropins, config_file):
                    assert not path.exists(), path
                remaining_archives = set(config_file.parent.glob(archive_pattern))
                assert archive in remaining_archives
                newly_archived, = remaining_archives - {archive}
                assert newly_archived.read_bytes() == config_before_removal
                assert archive.read_bytes() == installed_config
                assert stat.S_IMODE(newly_archived.stat().st_mode) == 0o600
                for path, contents in panel_data.items():
                    assert path.read_bytes() == contents
                assert sql(db_port, owner_query) == SERVICE
                assert sql(db_port, admin_query, SERVICE) == retained_admin

            if args.agent_installer:
                test_agent_uninstall(api, args.agent_installer.resolve(), args.agent_binary.resolve(), grpc_port,
                                     temporary, cli, isolated_host, remove_panel)
            else:
                remove_panel()
                if isolated_host:
                    assert not cli.exists(), 'Packaged manager remained after removing the last panel'
            assert subprocess.check_output(['systemctl', 'show', 'nekopass.service', '-p', 'MainPID', '--value']) == live_pid
            print('PASS native install, database reset, scoped uninstall, and reinstall with preserved data and Agent files')
        except Exception:
            unit_diagnostics(UNITS, test_passwords)
            raise
        finally:
            for unit in UNITS:
                subprocess.run(['systemctl', 'disable', '--now', unit], capture_output=True)
            for unit in UNITS:
                file = pathlib.Path('/etc/systemd/system') / unit
                assert file.resolve() == file
                file.unlink(missing_ok=True)
            for directory in DIRECTORIES:
                assert directory.resolve() == directory and SERVICE in directory.name
                if directory.exists():
                    shutil.rmtree(directory)
            update_lock(SERVICE).unlink(missing_ok=True)
            run(['systemctl', 'daemon-reload'])
            run(['runuser', '-u', 'postgres', '--', 'dropdb', '-p', db_port, '--if-exists', SERVICE], cwd='/')
            subprocess.run(['runuser', '-u', 'postgres', '--', 'dropuser', '-p', db_port, '--if-exists', SERVICE], cwd='/', check=True)
            if original_stat:
                shutil.copy2(backup, cli)
                os.chown(cli, original_stat.st_uid, original_stat.st_gid)
            else:
                cli.unlink(missing_ok=True)
            subprocess.run(['userdel', SERVICE], capture_output=True)
            subprocess.run(['groupdel', SERVICE], capture_output=True)


if __name__ == '__main__':
    main()
