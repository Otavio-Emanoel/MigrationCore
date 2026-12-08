FROM node:22-alpine

WORKDIR /app
COPY package.json /app/package.json
RUN npm install --omit=dev
COPY src /app/src

EXPOSE 8080
CMD ["node", "src/server.js"]
