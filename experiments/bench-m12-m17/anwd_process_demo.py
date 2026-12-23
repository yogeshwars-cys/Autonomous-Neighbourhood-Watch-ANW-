# Four anwd processes watch one real web server process. Scenario: the server is
# killed; then the leader node is killed and the server again; then the node returns.
import json, os, subprocess as sp, sys, time, urllib.request
D=os.path.dirname(os.path.abspath(__file__)); os.chdir(D); PY=sys.executable; N=4
get=lambda i: json.load(urllib.request.urlopen(f'http://127.0.0.1:{19100+i}/',timeout=2))
def up():
    try: urllib.request.urlopen('http://127.0.0.1:19080/',timeout=1); return True
    except Exception: return False
open('start.py','w').write(f'''import subprocess,sys,os
p=subprocess.Popen([sys.executable,"-m","http.server","19080","--bind","127.0.0.1","--directory",r"{D}"],stdin=subprocess.DEVNULL,stdout=subprocess.DEVNULL,stderr=subprocess.DEVNULL,creationflags=0x8|0x200)
open(r"{D}/svc.pid","w").write(str(p.pid)); open(r"{D}/starts.txt","a").write("x")
''')
keys={f'n{i}':sp.check_output(['./anwd.exe','-key',f'n{i}.key'],text=True).strip() for i in range(N)}
for i in range(N):
    a={'id':'web','probe':'http://127.0.0.1:19080/'}
    if i in (1,2): a['repair']=[PY,os.path.join(D,'start.py')]
    json.dump({'id':f'n{i}','listen':f'127.0.0.1:{19000+i}','peers':['127.0.0.1:19000','127.0.0.1:19001'],'key_file':f'n{i}.key','state_file':f'n{i}.json','roster':keys,
      'tick':'200ms','heartbeat':'400ms','probe_every':'500ms','probe_timeout':'1s','host':['cpu','mem'],'assets':[a],'allow_commands':True,'status':f'127.0.0.1:{19100+i}'},open(f'c{i}.json','w'))
def start(i): return sp.Popen(['./anwd.exe','-config',f'c{i}.json'],stdout=open(f'n{i}.log','a'),stderr=sp.STDOUT)
def wait(what,ok,limit=60):
    t=time.time()
    while time.time()-t<limit:
        try:
            if ok(): print(f'{what}: {time.time()-t:.1f}s',flush=True); return True
        except Exception: pass
        time.sleep(.1)
    print(f'{what}: NOT within {limit}s',flush=True); return False
def kill_svc(): sp.run(['taskkill','/F','/PID',open('svc.pid').read()],capture_output=True)
starts=lambda: len(open('starts.txt').read())
P={}
try:
    sp.run([PY,'start.py']); wait('service up',up)
    P={i:start(i) for i in range(N)}
    wait('one community, one leader',lambda: all(len(get(i)['members'])==N and get(i)['leader'] and get(i)['leader']==get(0)['leader'] for i in P))
    burn=[sp.Popen([PY,'-c','import time;t=time.time()\nwhile time.time()-t<150: pass']) for _ in range(4)]
    print('status',{k:get(0)[k] for k in('state','host','leader','assets')})
    kill_svc(); assert not up(); s0=starts()
    wait('1. service killed -> answering again',up); wait('   plan done everywhere',lambda: all('done' in get(i)['plans'].values() for i in P))
    print('   restarts run:',starts()-s0)
    lead=int(get(0)['leader'][1:]); P[lead].kill(); P[lead].wait(); live=[i for i in P if i!=lead]
    wait(f'2. leader n{lead} killed -> new leader',lambda: all(get(i)['leader'] not in('',f'n{lead}') and get(i)['leader']==get(live[0])['leader'] for i in live))
    kill_svc(); s0=starts(); wait('   service killed too -> answering again',up,100); print('   restarts run:',starts()-s0)
    P[lead]=start(lead); wait(f'3. n{lead} restarted from its state file -> full community',lambda: all(len(get(i)['members'])==N for i in P))
    for i in live[1:]: P[i].kill(); P[i].wait()
    kill_svc(); s0=starts(); r=wait('4. only 2 of 4 nodes left (no majority): repair must NOT happen',up,12); print('   restarts run:',starts()-s0)
    print('refused',{i:get(i).get('refused') for i in (live[0],lead)})
finally:
    for b in burn: b.kill()
    for p in P.values(): p.kill()
    kill_svc()
