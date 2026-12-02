import { Image } from 'antd';
import './ticket-symptom.css';

export function TicketSymptom({ text, images = [] }: { text: string; images?: string[] }) {
  const placeholders = text.match(/\[图片\]/g)?.length ?? 0;
  const description = placeholders > 0 && placeholders === images.length ? text.replaceAll('[图片]', '').trim() : text;

  return (
    <>
      {description && <p className="ticket-symptom__text">{description}</p>}
      {images.length > 0 && (
        <div className="ticket-symptom__images">
          <Image.PreviewGroup>
            {images.map((url, index) => (
              <Image
                key={url}
                src={url}
                alt={`提问人上传的问题图片 ${index + 1}`}
                aria-label={`预览问题图片 ${index + 1}`}
                loading="lazy"
                referrerPolicy="no-referrer"
              />
            ))}
          </Image.PreviewGroup>
        </div>
      )}
    </>
  );
}
