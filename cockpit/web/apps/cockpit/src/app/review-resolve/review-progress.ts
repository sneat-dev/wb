import { DestroyRef, Injectable, computed, effect, inject, signal } from '@angular/core'
import { FETCH, FleetStore } from '@sneat/dev-desk-fleet-data'

export interface ReviewJob { id: string; authority: string; status: string; items: { target?: {kind:string;id:string}; task?:string; label: string; state: string; error?: string; output?: string; progress?: string; operation_id: string }[] }
export interface ReviewSnapshot { jobs: ReviewJob[]; workers: { id: string; build: string; busy: boolean }[] }

/** One owner-only poll shared by the task list and its open panel. */
@Injectable({providedIn:'root'})
export class ReviewProgress {
  private readonly fetch=inject(FETCH)
  private readonly store=inject(FleetStore)
  private readonly readers=signal(0)
  private readonly enabled=computed(()=>this.readers()>0&&this.store.session()?.principal==='owner')
  readonly snapshot=signal<ReviewSnapshot>({jobs:[],workers:[]})
  readonly error=signal('')
  private timer?:ReturnType<typeof setTimeout>
  private pending=false
  private alive=true
  constructor(){
    effect(()=>{if(this.enabled()) void this.refresh();else {clearTimeout(this.timer);this.snapshot.set({jobs:[],workers:[]})}})
    inject(DestroyRef).onDestroy(()=>{this.alive=false;clearTimeout(this.timer)})
  }
  retain():void{this.readers.update((count)=>count+1)}
  release():void{this.readers.update((count)=>Math.max(0,count-1))}
  async refresh():Promise<void>{
    clearTimeout(this.timer)
    if(this.pending||!this.enabled()||!this.alive)return
    this.pending=true
    try{
      const response=await this.fetch('/api/v1/cockpit/review-resolve',{signal:AbortSignal.timeout(10_000)})
      if(!response.ok)throw new Error(`Worker progress could not be refreshed (${response.status}).`)
      const snapshot=await response.json() as ReviewSnapshot
      if(this.enabled()&&this.alive){this.snapshot.set(snapshot);this.error.set('')}
    }catch(error){if(this.enabled()&&this.alive)this.error.set(String(error))}
    finally{this.pending=false;if(this.enabled()&&this.alive)this.timer=setTimeout(()=>void this.refresh(),2000)}
  }
}
