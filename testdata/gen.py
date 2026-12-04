import json, hashlib, os, stat
R='/home/user/hopover/testdata'
def w(path, content, mode=0o644):
    p=os.path.join(R,path); os.makedirs(os.path.dirname(p),exist_ok=True)
    open(p,'w').write(content); os.chmod(p,mode)
def h(s): return hashlib.sha256(s.encode()).hexdigest()
def sha(s): return 'sha256:'+h(s)

# ---------------- filesystem tree ----------------
S='server1/'
w(S+'etc/os-release','PRETTY_NAME="Ubuntu 22.04.4 LTS"\nNAME="Ubuntu"\nVERSION_ID="22.04"\nID=ubuntu\nVERSION_CODENAME=jammy\n')
w(S+'etc/hostname','sample-vps\n')
w(S+'etc/passwd','root:x:0:0:root:/root:/bin/bash\ndeploy:x:1000:1000::/home/deploy:/bin/bash\n')
w(S+'etc/crontab','SHELL=/bin/sh\nPATH=/usr/local/sbin:/usr/local/bin:/sbin:/bin:/usr/sbin:/usr/bin\n\n17 *\t* * *\troot    cd / && run-parts --report /etc/cron.hourly\n25 6\t* * *\troot\ttest -x /usr/sbin/anacron || { cd / && run-parts --report /etc/cron.daily; }\n30 4 * * 0 root /usr/local/bin/cleanup-tmp.sh\n')
w(S+'etc/cron.d/backup-db','# nightly database backup\nMAILTO=admin@example.com\nDB_TOKEN_FILE=/root/.token\n0 3 * * * root /usr/local/bin/backup-db.sh >> /var/log/backup-db.log 2>&1\n')
w(S+'etc/cron.d/e2scrub_all','30 3 * * 0 root test -e /run/systemd/system || SERVICE_MODE=1 /usr/lib/x86_64-linux-gnu/e2fsprogs/e2scrub_all_cron\n')
w(S+'etc/cron.daily/logrotate','#!/bin/sh\n/usr/sbin/logrotate /etc/logrotate.conf\n',0o755)
w(S+'etc/cron.daily/site-snapshot','#!/bin/sh\ntar -czf /srv/misc/site-$(date +%F).tar.gz /var/www/site\n',0o755)
w(S+'var/lib/dpkg/info/e2fsprogs.list','/etc/cron.d/e2scrub_all\n')
w(S+'var/lib/dpkg/info/logrotate.list','/etc/cron.daily/logrotate\n')
w(S+'var/spool/cron/crontabs/deploy','*/10 * * * * tar -czf /srv/misc/site.tar.gz /var/www/site\n@reboot /srv/app1/bin/warmup.sh\n')
w(S+'usr/local/bin/cleanup-tmp.sh','#!/bin/bash\nfind /tmp -mtime +7 -delete\n',0o755)
w(S+'usr/local/bin/backup-db.sh','''#!/bin/bash
# dumps the app1 database and pushes it offsite
export PGPASSWORD=canarysecret123
DATE=$(date +%F)
OUT=/srv/backups/db-$DATE.sql.gz
docker exec app1-db-1 pg_dump -U app app | gzip > "$OUT"
rclone --config /root/.config/rclone/rclone.conf copy "$OUT" b2:mybucket/db
''',0o755)
w(S+'root/.config/rclone/rclone.conf','[b2]\ntype = b2\naccount = 000abc\nkey = CanaryRclonePass\n',0o644)
w(S+'etc/systemd/system/weekly-sync.timer','[Unit]\nDescription=Weekly sync\n\n[Timer]\nOnCalendar=Sun 02:00\nPersistent=true\n\n[Install]\nWantedBy=timers.target\n')
w(S+'etc/systemd/system/weekly-sync.service','[Unit]\nDescription=Weekly sync\n\n[Service]\nType=oneshot\nUser=root\nEnvironment=API_TOKEN=CanaryUnitToken1234567890\nEnvironmentFile=-/etc/default/sync\nExecStart=/usr/bin/rsync -a /srv/app1/data/ /mnt/backups/app1-data/\n')
os.makedirs(os.path.join(R,S,'etc/systemd/system/timers.target.wants'),exist_ok=True)
try: os.remove(os.path.join(R,S,'etc/systemd/system/timers.target.wants/weekly-sync.timer'))
except FileNotFoundError: pass
os.symlink('/etc/systemd/system/weekly-sync.timer',os.path.join(R,S,'etc/systemd/system/timers.target.wants/weekly-sync.timer'))
w(S+'etc/default/sync','SYNC_KEY=CanaryEtcDefaultSecret\n',0o600)

# app1 (running; override; .env; local build; bind data)
w(S+'srv/app1/docker-compose.yml','''name: app1
services:
  web:
    image: ghcr.io/example/web:${TAG}
    depends_on: [db, worker]
    env_file: [.env]
    environment:
      DB_HOST: db
      SECRET_KEY: CanaryComposeSecret99
    volumes:
      - ${DATA_DIR}:/app/data
      - ./config.yml:/app/config.yml:ro
    ports: ["8080:80"]
  worker:
    build: ./worker
    depends_on: [db]
  db:
    image: postgres:16
    environment:
      POSTGRES_PASSWORD: CanaryComposePg99
    volumes:
      - pgdata:/var/lib/postgresql/data
volumes:
  pgdata:
networks:
  default:
    name: app1_default
''')
w(S+'srv/app1/docker-compose.override.yml','services:\n  web:\n    environment:\n      DEBUG: "1"\n')
w(S+'srv/app1/docker-compose.prod.yml','services:\n  web:\n    image: ghcr.io/example/web:prod\n')
w(S+'srv/app1/.env','TAG=1.2.3\nDATA_DIR=./data\nDB_PASSWORD=CanaryDotEnvSecret!42\nAPI_KEY="CanaryApiKeyValue"\n',0o644)
w(S+'srv/app1/config.yml','setting: 1\n')
w(S+'srv/app1/data/readme.txt','data\n')
w(S+'srv/app1/worker/Dockerfile','FROM python:3.12\n')
# (.git is created by the test: git cannot store nested .git directories)
w(S+'srv/app1/bin/warmup.sh','#!/bin/sh\ncurl -s http://localhost:8080/ >/dev/null\n',0o755)

# stopped project (never started here), external network + named volume + bind
w(S+'srv/stopped/compose.yaml','''services:
  cache:
    image: redis:7
    networks: [shared_ext]
    volumes:
      - data:/data
      - ./conf:/usr/local/etc/redis
    depends_on: []
networks:
  shared_ext:
    external: true
volumes:
  data:
''')
w(S+'srv/stopped/conf/redis.conf','port 6379\n')

# portainer stack files live in the portainer data volume
w(S+'var/lib/docker/volumes/portainer_data/_data/compose/3/docker-compose.yml','services:\n  whoami:\n    image: traefik/whoami:v1.10\n')
w(S+'var/lib/docker/volumes/app1_pgdata/_data/PG_VERSION','16\n')
w(S+'var/lib/docker/volumes/app1_pgdata/_data/base/1/readme','x\n')

# NPM (docker run)
w(S+'srv/npm/data/nginx/proxy_host/1.conf','server {}\n')
w(S+'srv/npm/data/nginx/proxy_host/2.conf','server {}\n')
w(S+'srv/npm/data/keys.json','{}\n')
w(S+'srv/npm/letsencrypt/live/example.com/README','x\n')
w(S+'srv/npm/letsencrypt/live/other.org/README','x\n')

# backup output folder (dated dumps)
for d in ('2026-11-28','2026-11-29','2026-11-30'):
    w(S+'srv/backups/db-%s.sql.gz'%d,'dump\n')
# unrelated archive folder (not backup-like, undated)
w(S+'srv/misc/a.tar.gz','x\n'); w(S+'srv/misc/b.tar.gz','x\n')
# stock files in /var/backups must be ignored
w(S+'var/backups/dpkg.status.0','x\n'); w(S+'var/backups/passwd.bak','x\n'); w(S+'var/backups/group.bak','x\n')
# restic repo
for p in ('config','keys/k1','snapshots/s1','data/00/aa','index/i1','locks/.keep'):
    w(S+'srv/restic-repo/'+p,'x\n')
# unscheduled backup-ish script
w(S+'opt/tools/pg-backup-all.sh','#!/bin/bash\npg_dumpall -U postgres > /srv/backups/all-$(date +%F).sql\n',0o755)
for b in ('docker','gzip','tar','curl','rsync'):
    w(S+'usr/bin/'+b,'\x7fELF',0o755)
# symlink escaping the root: must never be followed
os.makedirs(os.path.join(R,S,'srv/escape'),exist_ok=True)
lp=os.path.join(R,S,'srv/escape/link-out')
try: os.remove(lp)
except FileNotFoundError: pass
os.symlink('/etc',lp)

# ---------------- docker fixtures ----------------
D='docker/'
imgs={
 'web':  dict(Id=sha('web'), RepoTags=['ghcr.io/example/web:1.2.3'], RepoDigests=['ghcr.io/example/web@'+sha('webdigest')], Created='2026-10-01T10:00:00Z', Size=123456789, Architecture='amd64', Config={'Labels':{'org.opencontainers.image.version':'1.2.3'}, 'Env':['IMAGE_BAKED_SECRET=CanaryImageEnv']}),
 'db':   dict(Id=sha('db'), RepoTags=['postgres:16'], RepoDigests=['postgres@'+sha('pgdigest')], Created='2026-09-01T10:00:00Z', Size=400000000, Architecture='amd64', Config={}),
 'worker':dict(Id=sha('worker'), RepoTags=['app1-worker:latest'], RepoDigests=[], Created='2026-11-01T10:00:00Z', Size=90000000, Architecture='amd64', Config={}),
 'npm':  dict(Id=sha('npm'), RepoTags=['jc21/nginx-proxy-manager:2.11.3'], RepoDigests=['jc21/nginx-proxy-manager@'+sha('npmdigest')], Created='2026-08-01T10:00:00Z', Size=500000000, Architecture='amd64', Config={}),
 'portainer':dict(Id=sha('portainer'), RepoTags=['portainer/portainer-ce:2.19.4'], RepoDigests=['portainer/portainer-ce@'+sha('ptdigest')], Created='2026-07-01T10:00:00Z', Size=300000000, Architecture='amd64', Config={}),
 'whoami':dict(Id=sha('whoami'), RepoTags=['traefik/whoami:v1.10'], RepoDigests=['traefik/whoami@'+sha('whoamidigest')], Created='2026-06-01T10:00:00Z', Size=6000000, Architecture='amd64', Config={}),
 'redis':dict(Id=sha('redis'), RepoTags=['redis:7','redis:7.2'], RepoDigests=['redis@'+sha('redisdigest')], Created='2026-05-01T10:00:00Z', Size=100000000, Architecture='amd64', Config={}),
 'legacy':dict(Id=sha('legacy'), RepoTags=['redis:6'], RepoDigests=['redis@'+sha('redis6digest')], Created='2025-05-01T10:00:00Z', Size=100000000, Architecture='amd64', Config={}),
}
def ctr(name, image, cfgimage, running=True, labels=None, env=None, cmd=None, mounts=None, nets=None, ports=None, restart='unless-stopped', hc=None, health=None, priv=False):
    st={'Status':'running' if running else 'exited','Running':running,'StartedAt':'2026-11-20T08:00:00Z'}
    if health: st['Health']={'Status':health}
    c={'Id':h('ctr-'+name),'Name':'/'+name,'Created':'2026-11-01T00:00:00Z','Image':imgs[image]['Id'],'State':st,
       'HostConfig':{'RestartPolicy':{'Name':restart},'NetworkMode':'default','Privileged':priv,'PortBindings':{k:[{'HostIp':'','HostPort':v}] for k,v in (ports or {}).items()}},
       'Mounts':mounts or [],
       'Config':{'Image':cfgimage,'Env':['PATH=/usr/bin']+(env or []),'Cmd':cmd,'Entrypoint':None,'Labels':labels or {},'Healthcheck':({'Test':hc} if hc else None)},
       'NetworkSettings':{'Networks':{n:{} for n in (nets or ['bridge'])}}}
    return c
def comp(project, wd, files, service, extra=None):
    l={'com.docker.compose.project':project,'com.docker.compose.service':service,'com.docker.compose.project.working_dir':wd,'com.docker.compose.project.config_files':files,'com.docker.compose.version':'2.29.1'}
    l.update(extra or {}); return l
files1='/srv/app1/docker-compose.yml,/srv/app1/docker-compose.override.yml'
containers=[
 ctr('app1-web-1','web','ghcr.io/example/web:1.2.3',labels=comp('app1','/srv/app1',files1,'web',{'com.docker.compose.depends_on':'db:service_healthy:true,worker:service_started:false','traefik.http.routers.web.rule':'Host(`example.com`)','traefik.http.middlewares.auth.basicauth.users':'admin:$apr1$CanaryLabelSecret$abcdefghijk','org.example.contact':'ops@example.com','org.example.checksum':'Zx9Qp3Lm7Vb2Nc8Tr5Yw1Kd4Hf6Gj0SaE'}),
     env=['DB_PASSWORD=CanaryEnvSecret!77','SECRET_KEY=CanaryComposeSecret99','DB_HOST=db'],
     cmd=['gunicorn','--bind','0.0.0.0:80','--token=CanaryTokenXYZ1234567'],
     mounts=[{'Type':'bind','Source':'/srv/app1/data','Destination':'/app/data','RW':True},{'Type':'bind','Source':'/srv/app1/config.yml','Destination':'/app/config.yml','RW':False}],
     nets=['app1_default'],ports={'80/tcp':'8080'},hc=['CMD-SHELL','curl -fsS -u admin:CanaryPw http://localhost/health'],health='healthy'),
 ctr('app1-db-1','db','postgres:16',labels=comp('app1','/srv/app1',files1,'db'),env=['POSTGRES_PASSWORD=CanaryComposePg99','PG_MAJOR=16','PG_VERSION=16.4-1.pgdg120+1'],
     mounts=[{'Type':'volume','Name':'app1_pgdata','Source':'/var/lib/docker/volumes/app1_pgdata/_data','Destination':'/var/lib/postgresql/data','Driver':'local','RW':True}],nets=['app1_default']),
 ctr('app1-worker-1','worker','app1-worker',labels=comp('app1','/srv/app1',files1,'worker',{'com.docker.compose.depends_on':'db:service_started:false'}),nets=['app1_default']),
 ctr('npm','npm','jc21/nginx-proxy-manager:2.11.3',env=['NPM_BUILD_VERSION=2.11.3','DB_SQLITE_FILE=/data/database.sqlite'],
     mounts=[{'Type':'bind','Source':'/srv/npm/data','Destination':'/data','RW':True},{'Type':'bind','Source':'/srv/npm/letsencrypt','Destination':'/etc/letsencrypt','RW':True}],ports={'80/tcp':'80','443/tcp':'443','81/tcp':'81'}),
 ctr('legacy-redis','legacy','redis:6',running=False,restart='no',cmd=['redis-server','--requirepass','CanaryRedisPass12345']),
 ctr('portainer','portainer','portainer/portainer-ce:2.19.4',mounts=[{'Type':'volume','Name':'portainer_data','Source':'/var/lib/docker/volumes/portainer_data/_data','Destination':'/data','Driver':'local','RW':True},{'Type':'bind','Source':'/var/run/docker.sock','Destination':'/var/run/docker.sock','RW':True}]),
 ctr('stack-whoami-1','whoami','traefik/whoami:v1.10',labels=comp('whoami','/data/compose/3','/data/compose/3/docker-compose.yml','whoami')),
 ctr('portainer-made','whoami','traefik/whoami:v1.10',labels={'io.portainer.accesscontrol.teams':'ops'}),
]
w(D+'containers.json',json.dumps(containers,indent=1))
w(D+'images.json',json.dumps([imgs[k] for k in ('web','db','worker','npm','portainer','whoami','legacy')],indent=1))
w(D+'image-redis7.json',json.dumps([imgs['redis']],indent=1))
anon=h('anon')
vols=[
 {'Name':'app1_pgdata','Driver':'local','Mountpoint':'/var/lib/docker/volumes/app1_pgdata/_data','Labels':{'com.docker.compose.project':'app1'}},
 {'Name':'portainer_data','Driver':'local','Mountpoint':'/var/lib/docker/volumes/portainer_data/_data','Labels':None},
 {'Name':'oldproj_cache','Driver':'local','Mountpoint':'/var/lib/docker/volumes/oldproj_cache/_data','Labels':{'com.docker.compose.project':'oldproj'}},
 {'Name':anon,'Driver':'local','Mountpoint':'/var/lib/docker/volumes/%s/_data'%anon,'Labels':None},
 {'Name':'stopped_data','Driver':'local','Mountpoint':'/var/lib/docker/volumes/stopped_data/_data','Labels':{'com.docker.compose.project':'stopped'}},
]
w(D+'volumes.json',json.dumps(vols,indent=1))
w(S+'var/lib/docker/volumes/oldproj_cache/_data/x','x\n')
os.makedirs(os.path.join(R,S,'var/lib/docker/volumes/%s/_data'%anon),exist_ok=True)
w(S+'var/lib/docker/volumes/%s/_data/y'%anon,'y\n')
w(S+'var/lib/docker/volumes/stopped_data/_data/z','z\n')
nets=[
 {'Id':h('n-bridge'),'Name':'bridge','Driver':'bridge','EnableIPv6':False,'Internal':False,'Labels':None,'IPAM':{'Config':[{'Subnet':'172.17.0.0/16'}]}},
 {'Id':h('n-app1'),'Name':'app1_default','Driver':'bridge','EnableIPv6':False,'Internal':False,'Labels':{'com.docker.compose.project':'app1'},'IPAM':{'Config':[{'Subnet':'172.18.0.0/16'}]}},
 {'Id':h('n-shared'),'Name':'shared_ext','Driver':'bridge','EnableIPv6':True,'Internal':False,'Labels':None,'IPAM':{'Config':[{'Subnet':'172.19.0.0/16'},{'Subnet':'fd00:dead:beef::/64'}]}},
]
w(D+'networks.json',json.dumps(nets,indent=1))

# command outputs
w('cmd/ip-addr.json',json.dumps([
 {'ifname':'lo','addr_info':[{'family':'inet','local':'127.0.0.1','prefixlen':8,'scope':'host'}]},
 {'ifname':'eth0','addr_info':[{'family':'inet','local':'203.0.113.10','prefixlen':24,'scope':'global'},{'family':'inet6','local':'2001:db8::10','prefixlen':64,'scope':'global'},{'family':'inet6','local':'fe80::1','prefixlen':64,'scope':'link'}]},
 {'ifname':'docker0','addr_info':[{'family':'inet','local':'172.17.0.1','prefixlen':16,'scope':'global'}]},
 {'ifname':'ens10','addr_info':[{'family':'inet','local':'10.0.0.2','prefixlen':32,'scope':'global'}]}],indent=1))
w('cmd/ss.txt','''tcp   LISTEN 0 4096   0.0.0.0:80     0.0.0.0:*  users:(("docker-proxy",pid=811,fd=4))
tcp   LISTEN 0 4096   0.0.0.0:443    0.0.0.0:*  users:(("docker-proxy",pid=830,fd=4))
tcp   LISTEN 0 128    0.0.0.0:22     0.0.0.0:*  users:(("sshd",pid=900,fd=3))
tcp   LISTEN 0 128       [::]:22        [::]:*  users:(("sshd",pid=900,fd=4))
tcp   LISTEN 0 4096 127.0.0.1:5432   0.0.0.0:*  users:(("postgres",pid=1000,fd=5))
udp   UNCONN 0 0   127.0.0.53%lo:53   0.0.0.0:*  users:(("systemd-resolve",pid=500,fd=13))
''')
w('cmd/df.txt','''Filesystem     Type     1-blocks        Used   Available Capacity Mounted on
/dev/sda1      ext4  42000000000 31000000000 11000000000      74% /
/dev/sdb1      ext4 100000000000 95000000000  5000000000      95% /mnt/data disk
''')
print('ok')
