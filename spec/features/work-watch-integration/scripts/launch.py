#!/usr/bin/env python3
"""Launch the existing Northwind 11045 Work/Watch integration in disposable state.

Requires a freshly built Backend integration-test binary, DataTug CLI binary,
and Apps dependencies with Firebase emulators installed. Source mutations occur
ONLY through the normal authenticated hosted Shipping API. The host materializes
accepted immutable SQLite revisions for the native SQL runners. No raw source
mutation, production credential or production project is used by this launcher.

SIGUSR1 restarts the combined Coordinator/Runner on its durable database.
SIGUSR2 toggles runner2 offline/online. SIGINT/SIGTERM export emulator state and
stop only the child PIDs owned by this process. Each --runtime must be NEW; this
is the deterministic reset boundary. Existing runtime directories are refused.
"""
from __future__ import annotations
import argparse
import copy
import hashlib
import importlib.util
import json
import os
from pathlib import Path
import re
import secrets
import signal
import socket
import subprocess
import threading
import time
from urllib.error import HTTPError
from urllib.parse import urlencode
from urllib.request import Request, urlopen


def private_json(path: Path, value) -> None:
    fd = os.open(path, os.O_WRONLY | os.O_CREAT | os.O_TRUNC, 0o600)
    with os.fdopen(fd, 'w') as stream:
        json.dump(value, stream, indent=2)
        stream.write('\n')
    path.chmod(0o600)


def free_port() -> int:
    with socket.socket() as listener:
        listener.bind(('127.0.0.1', 0))
        return listener.getsockname()[1]


def file_sha(path: Path) -> str:
    with path.open('rb') as source:
        digest = hashlib.file_digest(source, 'sha256')
    return digest.hexdigest()


def main() -> int:
    parser = argparse.ArgumentParser(description=__doc__, formatter_class=argparse.RawDescriptionHelpFormatter)
    parser.add_argument('--runtime', required=True, type=Path)
    parser.add_argument('--datatug', required=True, type=Path)
    parser.add_argument('--demo-repo', required=True, type=Path)
    parser.add_argument('--backend-test', required=True, type=Path)
    parser.add_argument('--apps-repo', required=True, type=Path)
    parser.add_argument('--use-running-emulators', action='store_true', help='Explicitly reuse caller-owned Auth9099/Firestore8180 instead of starting clean emulators')
    parser.add_argument('--local-owner-fixture', action='store_true', help='Required opt-in to isolated synthetic native source ownership')
    args = parser.parse_args()
    if not args.local_owner_fixture:
        parser.error('--local-owner-fixture is required for this synthetic fixture')
    runtime, binary, demo_repo, backend, apps = (p.resolve() for p in [args.runtime, args.datatug, args.demo_repo, args.backend_test, args.apps_repo])
    for path in [binary, backend, demo_repo/'scripts/watch-shipping-demo.py', apps/'firebase.json']:
        if not path.is_file():
            parser.error(f'required input unavailable: {path}')
    if runtime.exists():
        parser.error('choose a NEW runtime directory; existing state is never reset or overwritten')
    runtime.mkdir(mode=0o700, parents=True)
    spec = importlib.util.spec_from_file_location('existing_shipping_watch_demo', demo_repo/'scripts/watch-shipping-demo.py')
    demo = importlib.util.module_from_spec(spec)
    spec.loader.exec_module(demo)
    endpoint = f'http://127.0.0.1:{free_port()}'
    native = runtime/'native'
    native.mkdir(mode=0o700)
    projects = [demo.prepare(native/f'project-{i}', endpoint, 'work-watch', local_owner_fixture=True) for i in range(1, 4)]
    database = projects[0]/'.watch-demo/shipping.sqlite'
    for project in projects:
        manifest = json.loads((project/'datatug-project.json').read_text())
        manifest.update(id='project', environments=[{'id':'uat'}], environmentOrder=['uat'])
        private_json(project/'datatug-project.json', manifest)
        uat = project/'environments/uat'
        (project/'environments/training').rename(uat)
        (uat/'training.env.json').rename(uat/'uat.env.json')
        private_json(uat/'uat.env.json', {'id':'uat','dbServers':[{'driver':'sqlite3','catalogs':['shipping-working-copy']}]})
        private_json(uat/'catalogs/shipping-working-copy/shipping-working-copy.db.json', {'driver':'sqlite3','path':str(database)})
        for path in (project/'.watch-demo').glob('*.definition.json'):
            definition = json.loads(path.read_text())
            definition.update(namespace='work-watch', project='project', environment='uat')
            private_json(path, definition)
    names = ['alice', 'bob', 'carol', 'runner1', 'runner2', 'runner3']
    private_env = {'WATCH_TEST_'+name.upper(): secrets.token_urlsafe(36) for name in names}
    private_env['WATCH_TEST_DB'] = str(native/'coordinator.sqlite')
    private_json(native/'private.json', {'environment':private_env})
    credentials = [{'kind':'user','id':name,'accountId':name,'tier':'free','namespace':'work-watch','project':'project','environment':'uat','sharedEditor':name!='carol','email':name+'@work.example.test','tokenEnv':'WATCH_TEST_'+name.upper()} for name in names[:3]]
    credentials += [{'kind':'runner','id':'runner'+str(i),'namespace':'work-watch','project':'project','environment':'uat','tokenEnv':'WATCH_TEST_RUNNER'+str(i)} for i in range(1,4)]
    base = {'namespace':'work-watch','listen':endpoint.removeprefix('http://'),'storage':{'dalgoConnectionEnv':'WATCH_TEST_DB'},'credentials':credentials,'projectUIURLs':{'project':'http://127.0.0.1:4201/space/space/store/firestore/project/project'},'allowedOrigins':['http://127.0.0.1:4201','http://datatug.localhost:18843'],'notifications':{'emailSink':str(native/'mail')}}
    for i, project in enumerate(projects, 1):
        config = copy.deepcopy(base) if i == 1 else {'namespace':'work-watch'}
        config['runner'] = {'tokenEnv':f'WATCH_TEST_RUNNER{i}','coordinatorEndpoint':endpoint,'projectDir':str(project),'environment':'uat','principal':'local-watch-owner','evidenceDir':str(native/f'evidence-{i}'),'allowOpaqueSQL':True}
        private_json(native/f'daemon-{i}.json', config)
    native_env = dict(os.environ, **private_env)
    host_env = dict(os.environ, FIRESTORE_EMULATOR_HOST='127.0.0.1:8180', FIREBASE_AUTH_EMULATOR_HOST='127.0.0.1:9099', GCLOUD_PROJECT='demo-local-sneat-app', DATATUG_WORK_BROWSER_HOST='1', DATATUG_WORK_WATCH_NATIVE_SQLITE=str(database))
    # A caller's unrelated deployment mapping must never enter the bootstrap.
    host_env.pop('DATATUG_WORK_WATCH_CONFIG', None)
    children, logs, retired = {}, [], []
    stop_requested = threading.Event()
    commands = []
    emulator_owned = not args.use_running_emulators

    def record_pids():
        private_json(runtime/'pids.json', {'ownerPID':os.getpid(),'children':{name:process.pid for name,process in children.items()}})

    def start(name, command, env):
        log_path = runtime/f'{name}-{time.time_ns()}.log'
        log = log_path.open('wb'); logs.append(log)
        process = subprocess.Popen(command, env=env, cwd=runtime, stdout=log, stderr=log)
        children[name] = process; record_pids()
        return log_path

    def stop(name):
        process = children.pop(name, None)
        if process is None:
            return
        if process.poll() is None:
            process.terminate()
        try:
            process.wait(timeout=45 if name=='emulators' else 12)
        except subprocess.TimeoutExpired:
            process.kill(); process.wait(timeout=3)
        retired.append({'name':name,'pid':process.pid,'exitCode':process.returncode})
        record_pids()

    def wait(label, predicate, timeout=60):
        end = time.monotonic()+timeout
        while time.monotonic()<end:
            if stop_requested.is_set():
                raise InterruptedError('shutdown requested')
            for name, process in children.items():
                if process.poll() is not None:
                    raise RuntimeError(f'owned process {name} exited {process.returncode}; inspect private runtime log')
            try:
                value = predicate()
                if value:
                    return value
            except (OSError, HTTPError):
                pass
            time.sleep(.2)
        raise RuntimeError(f'timeout waiting for {label}')

    def watch(actor, path, payload=None):
        request = Request(endpoint+'/v1/watch/'+path, data=None if payload is None else json.dumps(payload).encode(), headers={'Authorization':'Bearer '+private_env['WATCH_TEST_'+actor.upper()],'Content-Type':'application/json'})
        with urlopen(request, timeout=5) as response:
            return json.load(response)

    def host_ready():
        with urlopen('http://127.0.0.1:8090/healthz', timeout=2) as response:
            return response.status==200

    def start_runner(i):
        command=[str(binary),'daemon','--run','--watch-config',str(native/f'daemon-{i}.json')]
        if i==1:
            command.insert(2,'--coordinate')
        # Remote runners receive only their own protocol credential; they have
        # no user credentials, coordinator storage connection or delivery config.
        env = native_env if i == 1 else {**{key:value for key,value in os.environ.items() if not key.startswith('WATCH_TEST_')}, f'WATCH_TEST_RUNNER{i}':private_env[f'WATCH_TEST_RUNNER{i}']}
        return start('runner'+str(i), command, env)

    def capture():
        meta=json.loads(Path(str(database)+'.receipt.json').read_text())
        receipt={'format':'datatug-work-watch-runtime/v1','ownerPID':os.getpid(),'endpoint':endpoint,'namespace':'work-watch','project':'project','environment':'uat','binarySHA256':file_sha(binary),'backendSHA256':file_sha(backend),'runnerCount':len(watch('alice','status')['runners']),'acceptedSource':meta,'sourceBytesMatchReceipt':file_sha(database)==meta['sha256'],'watches':[],'emailSinkFileCount':len(list((native/'mail').glob('*.json')))}
        for name in ['order-11045-shared','order-11045-one-shot']:
            definition=watch('alice','definition?'+urlencode({'id':name}))['definition']
            events=watch('alice','events?'+urlencode({'watchId':name}))['events']
            receipt['watches'].append({'id':name,'lifecycle':definition['lifecycle'],'mode':definition['mode'],'events':[{key:event.get(key) for key in ['id','kind','outcome','runId','occurredAt','checkId','checkVersion','checkRunRef','sourceFingerprint']} for event in events]})
        private_json(runtime/'receipt.json', receipt)

    signal.signal(signal.SIGINT, lambda *_:stop_requested.set())
    signal.signal(signal.SIGTERM, lambda *_:stop_requested.set())
    signal.signal(signal.SIGUSR1, lambda *_:commands.append('restart-coordinator'))
    signal.signal(signal.SIGUSR2, lambda *_:commands.append('toggle-runner2'))
    try:
        for port in ([8090,9099,8180,4400,4500,9150] if emulator_owned else [8090]):
            with socket.socket() as probe:
                if probe.connect_ex(('127.0.0.1',port))==0:
                    raise RuntimeError(f'port {port} is occupied; never adopt unrelated runtime processes')
        if emulator_owned:
            emulator_dir=runtime/'emulators';emulator_dir.mkdir(mode=0o700)
            for name in ['firebase.json','firestore.e2e.rules']:
                (emulator_dir/name).write_bytes((apps/name).read_bytes())
            command=[str(apps/'node_modules/.bin/firebase'),'emulators:start','--only','auth,firestore','--project','demo-local-sneat-app','--config',str(emulator_dir/'firebase.json'),'--export-on-exit',str(emulator_dir/'export')]
            start('emulators',command,dict(os.environ,JAVA_TOOL_OPTIONS='-Xms64m -Xmx512m'))
        def emulator_ready():
            with socket.create_connection(('127.0.0.1',9099),timeout=1),socket.create_connection(('127.0.0.1',8180),timeout=1):
                return True
        wait('Auth and Firestore', emulator_ready)
        backend_args=[str(backend),'-test.run','^TestWorkBrowserHost$','-test.count=1','-test.timeout=0','-test.v']
        log=start('backend-bootstrap',backend_args,host_env)
        wait('hosted source bootstrap',host_ready)
        match=re.search(r'WORK_BROWSER_SOURCE_READY environment=(\S+) identity=(\S+)',log.read_text())
        if not match or match.group(1)!='uat':
            raise RuntimeError('host did not report the expected exact source scope')
        scope={'environmentId':match.group(1),'identityDomain':match.group(2)}
        stop('backend-bootstrap')
        bridge={'bindings':[{'id':'shipping-uat','spaceId':'space','projectId':'project','endpoint':endpoint,'namespace':'work-watch','coordinatorProject':'project','environment':'uat','actors':{name:{'actorId':name,'token':private_env['WATCH_TEST_'+name.upper()]} for name in ['alice','bob']},'checks':[{'checkId':'shipping-carrier-assignment','checkVersion':'1','workCheckId':'shipping-request-received','scope':scope,'inputs':[{'name':'order_id','type':'integer','subjectId':'shipping-order-id'}]}]}]}
        config_path=runtime/'bridge-private.json';private_json(config_path,bridge)
        host_env['DATATUG_WORK_WATCH_CONFIG']=str(config_path)
        start('backend',backend_args,host_env);wait('configured Backend',host_ready)
        metadata=json.loads(Path(str(database)+'.receipt.json').read_text())
        if file_sha(database)!=metadata['sha256']:
            raise RuntimeError('native materialization does not match accepted hosted bytes')
        for i in range(1,4):
            start_runner(i)
        wait('three registered native runners',lambda:len(watch('alice','status')['runners'])==3)
        for name,source,visibility in [('order-11045-shared','order-11045-continuous.definition.json','shared'),('order-11045-one-shot','order-11045-assignment.definition.json','personal')]:
            definition=json.loads((projects[0]/'.watch-demo'/source).read_text())
            definition.update(id=name,title='Order 11045 delayed carrier assignment',visibility=visibility,lifecycle='paused',enabled=False)
            saved=watch('alice','definition',{'definition':definition,'operationId':name+'-create','expectedVersion':0})['definition']
            for actor in (['alice','bob'] if visibility=='shared' else ['alice']):
                watch(actor,'subscription',{'watchId':name,'channels':['in_app','email']})
            watch('alice','lifecycle',{'id':name,'lifecycle':'enabled','operationId':name+'-enable','expectedVersion':saved['version']})
        wait('real initial Watch trigger',lambda:bool(watch('alice','events?watchId=order-11045-shared')['events']))
        wait('two verifiable email sink deliveries',lambda:len(list((native/'mail').glob('*.json')))>=2)
        capture()
        print(json.dumps({'ready':True,'runtime':str(runtime),'endpoint':endpoint,'browser':'http://127.0.0.1:4201/space/space/store/firestore/project/project/watch/order-11045-shared','receipt':str(runtime/'receipt.json')}),flush=True)
        while not stop_requested.wait(.5):
            while commands:
                command=commands.pop(0)
                if command=='restart-coordinator':
                    stop('runner1');start_runner(1)
                    wait('coordinator restart',lambda:len(watch('alice','status')['runners'])==len([name for name in children if name.startswith('runner')]))
                elif command=='toggle-runner2':
                    if 'runner2' in children:stop('runner2')
                    else:start_runner(2)
                capture()
    except InterruptedError:
        pass
    finally:
        # Capture actual final evidence before stopping services, never credentials.
        try:
            if 'runner1' in children:capture()
        except Exception:
            # Best-effort evidence capture must never prevent owned-process cleanup.
            pass
        for name in list(reversed(children)):
            stop(name)
        for log in logs:log.close()
        private_json(runtime/'cleanup.json',{'ownerPID':os.getpid(),'children':retired,'allStopped':not children,'externalEmulatorsPreserved':not emulator_owned})
    return 0


if __name__=='__main__':
    raise SystemExit(main())
