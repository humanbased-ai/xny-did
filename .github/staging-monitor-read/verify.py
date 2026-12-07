import collections
import concurrent.futures
import datetime as dt
import http.client
import json
import math
import pathlib
import re
import socket
import subprocess
import sys
import time
import urllib.error
import urllib.parse
import urllib.request

root=pathlib.Path(sys.argv[1])
root.mkdir(parents=True,exist_ok=True)
api='https://monitoring.googleapis.com/v1/projects/humanbased-ai/location/global/prometheus/api/v1/query'
resolver='https://resolver.did.staging.xny.ai'
did='did:xny:00de05e5-3be2-48c3-9753-2b62d4c3c998'
sources=('checkpoint','indexer_rpc','reference_1','reference_2')
height='xny_did_indexer_base_height_blocks{namespace="xny-staging",job="did-indexer-base-lag"}[2m]'
fallback='did_resolver_rpc_fallback_total{namespace="xny-staging",job="did-resolver"}'
url_map='k8s2-um-w4me99m5-xny-staging-did-resolver-mhvmdfbf'
staged_checks={
    'fallbackErrorTotal':'sum('+fallback[:-1]+',reason="indexer_error"})',
    'fallbackMissTotal':'sum('+fallback[:-1]+',reason="did_miss"})',
    'control':'vector(1)',
}
combined=' or '.join('label_replace(('+expr+'),"observation","'+label+'","","")' for label,expr in staged_checks.items())
utc8=dt.timezone(dt.timedelta(hours=8))
safe_word=re.compile(r'[A-Z][A-Z_0-9]+')

class CheckFailed(Exception):
    def __init__(self, layer, result, status=None, mime=None, service=None):
        self.meta={'layer':layer,'result':result,'httpStatus':status,'contentType':mime,'apiStatus':service}
        super().__init__(layer+' '+result)

def timestamp(epoch):
    return dt.datetime.fromtimestamp(epoch,utc8).isoformat(timespec='seconds')

def http_json(url, token=None, layer='cloud_monitoring', body=None):
    headers={'Accept':'application/json','Cache-Control':'no-cache'}
    if token:
        headers['Authorization']='Bearer '+token
    if body is not None:
        headers['Content-Type']='application/json'
    try:
        req=urllib.request.Request(url,headers=headers,data=None if body is None else json.dumps(body).encode())
        with urllib.request.urlopen(req,timeout=8) as resp:
            mime=resp.headers.get_content_type()
            if mime!='application/json' and not mime.endswith('+json'):
                raise CheckFailed('http_response','non_json',resp.status,mime)
            try:
                return json.load(resp)
            except ValueError:
                raise CheckFailed('http_response','invalid_json',resp.status,mime) from None
    except urllib.error.HTTPError as exc:
        mime=exc.headers.get_content_type()
        status=None
        if mime=='application/json':
            try:
                err=json.loads(exc.read(8192)).get('error',{})
                value=err.get('status') or err.get('type') if isinstance(err,dict) else None
                if isinstance(value,str) and safe_word.fullmatch(value):
                    status=value
            except (OSError, ValueError, http.client.HTTPException):
                pass
        if mime == 'text/html':
            cause='non_api_http_response'
        elif layer in ('cloud_monitoring','cloud_logging') and exc.code in (401,403):
            cause='google_auth'
        else:
            cause=layer
        raise CheckFailed(cause,'http_error',exc.code,mime,status) from None
    except (urllib.error.URLError, OSError, http.client.HTTPException) as exc:
        detail=type(exc.reason).__name__ if isinstance(exc,urllib.error.URLError) else type(exc).__name__
        raise CheckFailed('transport',detail) from None

def fetch_credentials():
    try:
        proc=subprocess.run(['gcloud','auth','application-default','print-access-token','--quiet'],
                            capture_output=True,text=True,timeout=20)
    except subprocess.TimeoutExpired:
        raise CheckFailed('workload_identity','token_command_timeout') from None
    token=proc.stdout.strip()
    if proc.returncode or not token:
        raise CheckFailed('workload_identity','application_default_credential_unavailable')
    return token

class Credentials:
    def __init__(self):
        self.value=None
        self.next_check=0
        self.fetches=0
        self.token_rotations=0

    def get(self, force=False):
        if force or self.value is None or time.monotonic()>=self.next_check:
            previous=self.value
            self.value=fetch_credentials()
            self.next_check=time.monotonic()+300
            self.fetches+=1
            self.token_rotations+=bool(previous and previous!=self.value)
        return self.value

def query(expr, at, token):
    parameters=urllib.parse.urlencode({'query':expr,'time':at})
    val=http_json(api+'?'+parameters,token)
    if val.get('status')!='success':
        raise CheckFailed('cloud_monitoring','unsuccessful_query')
    return val['data']['result']

def heights(rows, at):
    groups=collections.defaultdict(dict)
    for r in rows:
        source=r['metric'].get('source')
        pod=r['metric'].get('pod')
        if source in sources and pod:
            groups[pod][source]={ts:int(float(v)) for ts,v in r['values'] if 0<=at-ts<=100}
    complete=[]
    for pod,g in groups.items():
        if set(g) != set(sources):
            continue
        same_times=set.intersection(*(set(g[s]) for s in sources))
        if same_times:
            ts=max(same_times)
            h={s:g[s][ts] for s in sources}
            if min(h.values())>0:
                complete.append((ts,pod,h))
    if not complete:
        raise CheckFailed('data','missing_aligned_heights')
    ts,pod,h=max(complete)
    low=min(h['reference_1'],h['reference_2'])
    return {'heightSampleAt':timestamp(ts),'heightAgeSeconds':round(at-ts,1),'collectorPod':pod,
            'heights':h,'upstreamLagBlocks':max(0,low-h['indexer_rpc']),
            'checkpointLagBlocks':max(0,min(low,h['indexer_rpc'])-h['checkpoint'])}

def live_values(rows):
    pairs=[(r['metric'].get('observation'),float(r['value'][1])) for r in rows]
    values=dict(pairs)
    if len(pairs)!=len(values) or set(values)!=set(staged_checks) or not all(math.isfinite(v) and v>=0 for v in values.values()):
        missing=','.join(sorted(set(staged_checks)-set(values))) or 'invalid_or_duplicate'
        raise CheckFailed('data',missing)
    if values.pop('control')!=1:
        raise CheckFailed('data','unexpected_monitoring_control')
    return values

def staging_lb_counts(at, token):
    def iso(t):
        return dt.datetime.fromtimestamp(t,dt.timezone.utc).isoformat(timespec='seconds').replace('+00:00','Z')
    # Use completed logs from the actual staging ingress and require observed traffic.
    end=int(at)-90
    start=end-300
    filt=(f'resource.type="http_load_balancer" resource.labels.url_map_name="{url_map}" '
          f'timestamp >= "{iso(start)}" timestamp < "{iso(end)}" httpRequest.status >= 100')
    params={'resourceNames':['projects/humanbased-ai'],'filter':filt,'pageSize':100,'orderBy':'timestamp desc'}
    seen=set()
    total=errors=0
    while True:
        payload=http_json('https://logging.googleapis.com/v2/entries:list',token,layer='cloud_logging',body=params)
        for entry in payload.get('entries',[]):
            log_id=(entry['logName'],entry.get('insertId'),entry['timestamp'])
            if log_id in seen:
                continue
            seen.add(log_id)
            status=entry['httpRequest']['status']
            if 100<=status<600:
                total+=1
                errors+=500<=status<600
        continuation=payload.get('nextPageToken')
        if not continuation:
            break
        params['pageToken']=continuation
        if len(seen)>1500:
            raise CheckFailed('cloud_logging','validation_log_volume_exceeded')
    if total<=0:
        raise CheckFailed('data','staging_ingress_no_observed_traffic')
    return {'request5m':total,'errors5m':errors,'errorRate5m':errors/total,
            'ingressWindowEnd':timestamp(end),'ingress5xxSource':'cloud_logging_http_load_balancer'}

def warm_traffic():
    response=http_json(resolver+'/1.0/identifiers/'+did,layer='staging_resolver')
    if response.get('id') != did:
        raise CheckFailed('staging_resolver','did_response_mismatch')

def poll(credentials):
    retries=[]
    for attempt in range(2):
        try:
            token=credentials.get(force=attempt>0 and retries[-1]['httpStatus']==401)
            at=time.time()
            with concurrent.futures.ThreadPoolExecutor(max_workers=3) as pool:
                ag=pool.submit(query,height,at,token)
                stats=pool.submit(query,combined,at,token)
                lb=pool.submit(staging_lb_counts,at,token)
                return {'evaluatedAt':timestamp(at),**heights(ag.result(),at),**live_values(stats.result()),**lb.result(),'retries':retries}
        except CheckFailed as err:
            retries.append(err.meta)
            if attempt==1 or err.meta['layer']=='workload_identity':
                return {'errors':retries}
            time.sleep(2)

def emit(path, row):
    row={'recordedAt':timestamp(time.time()),**row}
    with path.open('a') as f:
        f.write(json.dumps(row)+'\n')
    if row.get('kind')!='sample' or row.get('errors'):
        print(json.dumps(row),flush=True)

def scheduled_delay(clock_at, wall_at, step, mono_now, wall_now):
    return max(mono_now-(clock_at+step), wall_now-(wall_at+step))

def run():
    path=root/'verified-samples.jsonl'
    credentials=Credentials()
    # Warm the load balancer's offset series with successful lookup traffic.
    for _ in range(12):
        traffic=None
        try:
            warm_traffic()
        except CheckFailed as err:
            traffic=err.meta
        reading=poll(credentials)
        emit(path,{'kind':'preflight','trafficError':traffic,**reading})
        if 'errors' not in reading and not traffic:
            break
        time.sleep(30)
    else:
        raise SystemExit('staging signals never became healthy in preflight')
    clock_at, wall_at = time.monotonic(), time.time()
    emit(path,{'kind':'start','windowStart':timestamp(wall_at),'windowEnd':timestamp(wall_at+3600)})
    samples=[]
    for index in range(61):
        step=60*index
        time.sleep(max(0,clock_at+step-time.monotonic()))
        now=time.time()
        delay=scheduled_delay(clock_at,wall_at,step,time.monotonic(),now)
        if delay>20:
            emit(path,{'kind':'sample','slot':index,'errors':[{'layer':'runner','result':'missed_live_deadline'}],'scheduleDelaySeconds':round(delay,1)})
            raise SystemExit('staging live window interrupted by execution stall')
        began=time.monotonic()
        try:
            warm_traffic()
            data=poll(credentials)
        except CheckFailed as err:
            data={'errors':[err.meta]}
        latency=max(time.monotonic()-began,time.time()-now)
        if latency>50:
            data={'errors':[{'layer':'runner','result':'read_overran_sampling_window'}],'delayedRead':data}
        row={'kind':'sample','slot':index,'scheduleDelaySeconds':round(delay,2),'durationSeconds':round(latency,2),**data}
        emit(path,row)
        samples.append(row)
        if index%10==0:
            print(json.dumps({'processed':index+1,'valid':sum('errors' not in s for s in samples),'authChecks':credentials.fetches}),flush=True)
    passed=[s for s in samples if 'errors' not in s]
    summary={'windowStart':timestamp(wall_at),'windowEnd':timestamp(wall_at+3600),'planned':61,'valid':len(passed),
             'credentialChecks':credentials.fetches,'accessTokenRotations':credentials.token_rotations,
             'successfulRetries':sum(len(s['retries']) for s in passed),
             'maximumHeightAgeSeconds':max((s['heightAgeSeconds'] for s in passed),default=None),
             'maximumUpstreamLagBlocks':max((s['upstreamLagBlocks'] for s in passed),default=None),
             'maximumCheckpointLagBlocks':max((s['checkpointLagBlocks'] for s in passed),default=None),
             'ingress5xxSource':'cloud_logging_http_load_balancer',
             'minimumLoggedIngressRequestsPerWindow':min((s['request5m'] for s in passed),default=None),
             'maximumResolver5xxRate':max((s['errorRate5m'] for s in passed),default=None),
             'fallbackErrorTotalRange':[min((s['fallbackErrorTotal'] for s in passed),default=None),max((s['fallbackErrorTotal'] for s in passed),default=None)],
             'fallbackMissTotalRange':[min((s['fallbackMissTotal'] for s in passed),default=None),max((s['fallbackMissTotal'] for s in passed),default=None)]}
    (root/'summary.json').write_text(json.dumps(summary,indent=2)+'\n')
    print(json.dumps(summary),flush=True)
    return 0 if len(passed)==61 else 1

if __name__=='__main__':
    sys.exit(run())
