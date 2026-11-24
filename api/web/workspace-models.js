import {STLLoader} from './vendor/STLLoader.js';

export async function convertModel(model,headers,api){
  if(model.mesh_available)return api(`/workspace/models/${model.id}/mesh`);
  const response=await fetch(`/workspace/models/${model.id}/original`,{headers:headers(),credentials:'omit',redirect:'error',signal:AbortSignal.timeout(60000)});
  if(!response.ok)throw new Error('Cannot read cached model');
  const buffer=await response.arrayBuffer();let data;
  if(model.format==='step'){
    data=await new Promise((resolve,reject)=>{
      const worker=new Worker('/assets/model-worker.js');const timer=setTimeout(()=>{worker.terminate();reject(new Error('STEP conversion exceeded 45 seconds. Original retained; simplified geometry remains available.'))},45000);
      const stop=()=>{clearTimeout(timer);worker.terminate()};
      worker.onmessage=({data})=>{stop();data.error?reject(new Error(data.error)):resolve(data)};
      worker.onerror=e=>{stop();reject(new Error(e.message||'STEP converter unavailable'))};worker.postMessage({buffer},[buffer]);
    });
  }else{
    const g=new STLLoader().parse(buffer),positions=Array.from(g.attributes.position.array);
    data={units:'mm',converter:'STLLoader; STL units assumed millimeters',meshes:[{name:model.name,positions,indices:Array.from({length:positions.length/3},(_,i)=>i)}]};g.dispose();
  }
  return api(`/workspace/models/${model.id}/mesh`,'PUT',data);
}
